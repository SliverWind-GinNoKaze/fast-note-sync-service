# Sync Next 第二至四轮

本地实验分支 `codex/sync-next`，基于第一轮 d18d0c11。没有发布版本或生产迁移。第一轮文档保留当时的状态，本页更新其一致性边界和请求契约。

## 部署边界

使用全新的工作目录、数据库、正文、临时上传目录、索引、Journal 和监听端口。每份数据仅运行一个服务进程。两个开关均默认关闭。在隔离实例已有的 server 配置段中设置以下两项，再重启实例。

```yaml
server:
  require-note-commit: true
  require-resource-commit: true
```

第一项控制笔记，第二项控制配置、附件和目录。旧插件不能直接切到该实例。先完成客户端持久队列、协议协商、升级阻塞和冲突重提。严格提交必须使用已有库。关闭自动迁移时，按 internal/model 中 OperationReceipt 与 SyncOutbox 的模型预建表并补齐 kind 字段。SQLite 的四个资源库都需要相应表。Journal 必须使用独立可写目录。禁用 Journal 时待发记录会积压。

不要在未处理恢复标记或在途命令时切回旧程序。升级前备份整套实例，恢复时保持数据库、文件、回执、恢复目录与 Journal 同一时间点。禁止单独删除恢复标记或回执。

## 第二轮 · 文件恢复

提交 597717b3。严格写入替换目标前在用户目录保存原文件的硬链接或私有副本。新文件使用缺席标记。数据库重新打开前按逻辑库、操作键、类型和目标 ID 查回执。已提交时保留新文件，未提交时回滚。无法判断的标记会阻止对应库打开。同一目标残留标记阻止后继严格替换。

作用范围为每条命令至多一份目标正文。重命名保留源文件和墓碑。历史快照、分享、索引和其他派生任务仍有独立的提交后处理。进程退出验证不代表断电或存储设备损坏测试。

## 第三轮 · Journal 投递

提交 2bfce766。资源元数据、回执和待发记录在同一个数据库事务中写入。启动、严格提交或重放 ACK 前、SyncWatch 读取序列前尝试投递。Journal 保存每个类型的最后一次投递键，落盘后才删除待发记录。投递失败保留记录并暂缓返回 SyncHead。ACK 表示业务提交已成功，不保证所有接收端已更新。

Journal 只包含变更提示，通过差量读取恢复。实时广播仅首次执行，不重复推进序列。没有后台定时扫描。回执暂不回收，容量与失败积压需要持续观察。

## 第四轮 · 严格 WebSocket 写入

| 对象 | 写入 | 单项删除 | 重命名 |
| --- | --- | --- | --- |
| 笔记 | NoteCommit | NoteCommitDelete | NoteCommitRename |
| 配置 | SettingCommit | SettingCommitDelete | 原 WebSocket 无此动作 |
| 附件 | FileCommit | FileCommitDelete | FileCommitRename |
| 目录 | FolderCommit | FolderCommitDelete | FolderCommitRename |

- 最终响应动作是请求动作后缀 Ack。JSON 和 Protobuf 复用原类型对应的 ACK 数据。每个新意图生成全新 clientOpId，不跨资源类型复用。重连可变更 context，原语义和 ID 必须保持。收到 OP_ID_REUSED 停止重试。遇到 REVISION_CHANGED 重新获取远端再决策。
- 写入沿用 NoteModifyOrCreateRequest，正毫秒 ctime 和 mtime。创建要求 baseHash 为 absent，目标不得存在或有墓碑。更新要求基于已读取的精确版本。计算方式见第一轮，数字为原对象 lastTime 与 mtime，正文使用原始字节，目录使用空字节串。
- 文件清单 content 为十进制字节数、一个半角冒号、64 位小写 SHA-256。contentHash 使用现有兼容散列。收到 FileUpload 后按 sessionId 与 chunkSize 发送 00 二进制分块。空文件发送第 0 块空数据。完成后校验字节数和两种摘要。已提交重试直接收到 FileCommitAck。同路径不同命令不能接管活跃会话。
- 删除和重命名共用 internal/proto/v1/structure.proto 的 StructureCommitRequest。传 vault、path、baseHash、clientOpId 和可选 context。重命名另传 oldPath，版本针对源对象，目标必须缺席。目录仅支持创建和空目录单项变更，先建父目录，逐项处理子内容，禁止推断递归删除权限。
- 严格模式拒绝对应旧写入口。笔记、附件和目录批量同步只接受 pull 方向。配置列表不能附带删除项，整库 SettingClear 被阻止。HTTP、其他管理写入、跨库原子树操作和客户端尚未纳入这套契约。不要与旧写入流程混用。

## 验收

Linux 单实例、临时 SQLite、环回 WebSocket 和临时 Journal。构建成功。定向竞态检查通过 23 项顶层测试，包含真实子进程退出、恢复隔离、跨库待发事件、Journal 故障重试和重启去重、乱序上传、并发会话、四类资源结构变更、旧入口限制。没有进行全库轮询。尚未验证 MySQL、PostgreSQL、Windows、断电和多实例并发。

```sh
go build -o /dev/null .
go test -race ./internal/dao ./internal/service ./internal/routers/websocket_router ./pkg/app -run '^(TestNoteCommit.*|TestRecoverResource.*|TestResourceCommit|TestStrict.*|TestSyncOutbox.*|TestScopedProgressAndRestart|TestSyncJournalRestartReplayAndCorruption|TestReplayBoundary|TestMalformedUploadChunksNeverAdvancePrefix|TestClientOpID_MapperRoundTrip|TestNoteRepository_SQLFailurePreservesContent|TestResourceWrite_RollbackAfterReplacement|TestNoteService_(RenameTargetSQLFailurePreservesSource|ChangedVersionAfterCheckRejectsStaleMerge)|TestSyncDirectionProtocol)$' -count=1
```
