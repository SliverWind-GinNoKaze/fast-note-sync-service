# 服务端核验清单

[返回交接记录](CODEX_HANDOFF.md) · 适用于 #560 的 `dc782f1`，配合 #357 的 `201cf0b`。以下复选框留给下一轮核验。

## 本地复跑

在仓库根目录使用 Go 1.27。先跑设备查询相关用例，再跑完整构建和回归。

```bash
git status -sb
git ls-remote origin refs/heads/codex/log-device-origins
go test -count=1 -run 'Origins' -v ./internal/dao ./internal/routers/api_router
go test -count=1 ./internal/dao ./internal/service ./internal/routers ./internal/routers/api_router ./internal/middleware ./pkg/app
go build ./...
go test -count=1 -timeout 4m ./...
```

若全量测试仍仅有路径校验失败，可在独立检出的上游 `0870a27` 执行 `go test -count=1 -run '^TestValidateSafeRelPath$' ./pkg/util` 对照。其他失败单独调查。

## 设备来源与兼容性

- [ ] **接口权限**　使用隔离的测试账号和库。允许当前库的笔记读取时可查笔记，禁止访问的库和没有读取权限的资源不能返回设备信息。检查业务码及响应内容。
- [ ] **请求边界**　测试空库名、缺少哈希、空项、溢出、96 项和 97 项。单次最多 96 项，合法边界为 -2147483648 至 2147483647。
- [ ] **路径隔离**　在同一哈希下写入两条测试路径。分别检查不同用户、库和资源类型，结果只包含当前授权范围的记录。最新成功记录缺少设备名时不沿用更早的设备。
- [ ] **响应最小化**　检查 `Cache-Control: no-store`，`data.items` 每条仅含 `path`、`clientName` 和 `action`。无结果时为空数组。
- [ ] **双设备**　用实际插件同步笔记、附件、目录、配置。检查异步日志尚未写入、日志清理、重命名和删除场景。来源提示为空时同步仍正常。
- [ ] **兼容性**　旧客户端连接新服务端，新客户端连接旧服务端。确认可选查询失败不会中断同步。

记录提交、Go 版本、数据库类型、设备和资源类型、预期及实际结果。使用测试数据，避免提交真实令牌、账户信息或日志。
