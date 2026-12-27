# Fast Note Sync 服务端交接 · 2026-12-27

**下一步**　从 [核验清单](CODEX_CHECKLIST.md) 的权限和双端兼容性测试开始。[配套客户端交接](https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync/blob/codex/ui-ux-handoff/CODEX_HANDOFF.md)

## 当前约定

- 本轮只核验同步日志、冲突对比和可选的设备查询。两个上游 PR 均保持 **Draft**，等维护此 fork 的作者核验。暂不推送到 PR 分支、不更新上游文案、不转正式评审、不合并、不发版。
- PR 标题和正文用简体中文。客户端按上游 `.github/PULL_REQUEST_TEMPLATE.md` 逐项填写，服务端没有独立模板，按相同结构列出 Go 检查项。新版文案仍待核验。
- 交接分支 `codex/ui-ux-handoff` 以当时的 PR 提交为父提交，只新增两份文档。可在此复测。后续若要修复，请从最新的对应 PR 来源分支另开工作分支，避免把交接文件带进上游。
- [客户端 #354](https://github.com/haierkeys/obsidian-fast-note-sync/pull/354) 已关闭，提交 `950aeff` 完整保留在 #357。无需重复移植。Smart Sync（客户端 #353、#356、#358）和 vNext（客户端 #355、#359，服务端 #557、#558、#559）是独立草稿，保持分开。

## 两端版本

| 项目 | 上游草稿 | fork 来源分支 | 核验提交 | 上游 master 基线 |
| --- | --- | --- | --- | --- |
| Obsidian 插件 | [#357](https://github.com/haierkeys/obsidian-fast-note-sync/pull/357) | `codex/log-diagnostics` | [201cf0b](https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync/commit/201cf0b9824b2028cfb0038614de62e5b35f578d) | `554127c` |
| Go 服务 | [#560](https://github.com/haierkeys/fast-note-sync-service/pull/560) | `codex/log-device-origins` | [dc782f1](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/commit/dc782f112bfcab9cfe6972764d2c8293b15b5311) | `0870a27` |

先用 `git status -sb` 查看工作区，再用 `git ls-remote origin refs/heads/分支名` 核对来源分支。若提交已变化，按新差异补测，保留下方历史结论的版本范围。

## 已完成

- `internal/routers/router_api.go` 与 `internal/routers/api_router/handler_sync_origins.go` 注册四个只读路由，核对登录身份、授权库范围和参数。库名解析仅使用已有库，响应设置 `Cache-Control: no-store`。
- `internal/domain/domain_sync_log.go`、仓储测试替身和 `internal/service/sync_log_service.go` 增加设备查询。具体 SQL 在 `internal/dao/sync_log_repository.go` 的 `LatestOrigins`，先选成功记录中每个路径的最大 ID，再排除空设备名，避免误用历史设备。
- 本次只增加可选接口及测试。数据库结构、WebSocket 协议、管理界面、部署分支和版本均未改动。

## 两端约定

客户端只对缺少直接设备名、路径明确且符合条件的成功接收记录补查。消息自带的设备名显示为“来自”，日志补查结果显示为“最近变更”。后者只说明查询时该路径最近的成功记录，不能证明历史版本作者或对端落盘。

`GET /api/{note,file,folder,setting}/origins` 沿用各资源读取权限。请求携带 `vault` 和 `hashes`，每批最多 96 个逗号分隔的有符号 32 位路径哈希。响应 `data.items` 只含 `path`、`clientName`、`action`。服务按用户、库、类型和完整路径隔离。客户端核对路径和动作，缺失、过期或不匹配时留空。服务端异步写日志，有些记录可能尚未写入或已清理。

## 已有验证

在 `dc782f1` 上以 Linux、Go 1.27.5 验证，构建及六个相关包通过。全量测试有 44 个包通过，唯一失败为 `pkg/util.TestValidateSafeRelPath` 的 `C:note.md` 用例。在未改动的上游 `0870a27` 单独复现，保留为独立问题。

客户端 `201cf0b` 通过 HTTP 调用实际鉴权中间件、查询处理器和 SQLite，使用测试账号和模拟库服务。四类资源提示、跨库拒绝和只读笔记账号无法读取附件均通过。临时联调脚本未纳入项目，真实双端仍待核验。
