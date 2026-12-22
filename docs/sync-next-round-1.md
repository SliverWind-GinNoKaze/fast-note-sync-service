# Sync Next 第一轮 · NoteCommit

基线为 a1c1f22d，包含方案 A 的 20 个文件。此分支是服务端协议实验，尚未对应任何正式插件版本。

## 隔离与切换

仅在独立实例启用。使用全新的工作目录、配置、数据库、正文目录、索引、Journal 和监听端口。不要挂载生产 storage，也不要让两个进程共享同一数据目录。Git 工作树只隔离源码，不隔离绝对路径、外部数据库或端口。

在该实例配置文件已有的 server 段中设置 `require-note-commit: true` 后重启。默认 false，此时 NoteModify 保持原行为，NoteCommit 返回 NOTE_COMMIT_DISABLED。启用后 NoteModify 返回 NOTE_COMMIT_REQUIRED，禁止静默回退。库须预先存在。旧插件尚不能直接连接严格实例做正常同步。

首次严格写入在用户数据库按需创建 operation_receipt 表。禁用自动迁移时须预建该表，缺表时写入失败。回执须与业务表留在同一数据库才能共同提交。不要独立清空回执或只恢复正文。回退实验时停掉隔离实例，保留整套数据，原实例无需改动。若严格实例已接收真实写入，切换协议前必须先对账并处理在途操作。

## 契约

- WebSocket 动作 NoteCommit 和 NoteCommitAck 分别复用 JSON / Protobuf 的 NoteModifyOrCreateRequest 和 NoteModifyAckMessage 结构。使用独立动作避免旧端按旧语义处理。连接仍需认证、目标库授权和 note_w。
- clientOpId 必填，1–128 个 ASCII 字母、数字、点、下划线、冒号或连字符。建议每次新操作生成 UUID，持久化原请求后再发包。断线可更换连接和 context，重试必须保留 ID、正文、路径、基线和时间。作用域为用户和库 ID。
- path 为规范化路径。提供 pathHash 时必须匹配。contentHash 使用原 EncodeHash32，ctime、mtime 使用正毫秒值。禁止 createOnly、baseHashMissing 和 isConflictResolved 标志。
- 创建使用 baseHash = absent，已有行、墓碑或路径歧义均拒绝。更新使用 baseHash = sha256: 加 64 位小写十六进制摘要。摘要输入依次为原记录 lastTime 十进制、冒号、原 mtime 十进制、冒号、原正文 UTF-8 字节。不做换行转换。这里的 lastTime 来自该对象，不能用全库游标代替。
- 成功 ACK 返回 path、pathHash、clientOpId 和原提交 lastTime。同一操作重放只返回原回执，不重复广播或排入历史任务。重放结果不表示当前最新版，不得用于推进全库游标。
- 失败检查 status 和 details。REVISION_CHANGED 需重取远端、按策略决定下一步，并为新意图生成新 ID。OP_ID_REUSED 表示已提交的 ID 被用于不同意图。超时和未知结果保留原请求，禁止降级为 NoteModify。

## 一致性边界

单服务进程内共享操作锁和路径锁，事务内先查回执，再校验目标状态，笔记元数据和回执共同提交。沿用正文替换与回滚机制。提交后才触发索引、历史、统计和广播等处理。

首轮只覆盖 WS 笔记正文创建和更新。未统一 HTTP、删除、重命名、附件、配置及目录。严格提交遇到基线变化直接拒绝，不擅自选择合并策略。尚未实现客户端离线队列、能力协商和自动冲突重提。

数据库事务无法覆盖进程在文件替换后、SQL 提交前突然退出的窗口。提交后进程退出或队列超时也可能漏发通知。下一轮优先补恢复记录与事务内待发事件，再接 Journal。回执当前无自动过期，后续需要客户端确认水位再做回收。未验证多实例、MySQL 和 PostgreSQL。

## 定向验证

```sh
go test ./internal/dao ./internal/service ./internal/routers/websocket_router -run '^TestNoteCommit' -count=1
go build -o /dev/null .
```

覆盖回执插入失败回滚、数据库重开后迟到重试、操作 ID 复用、跨库隔离、墓碑保护、并发重复请求、并发版本竞争，以及两种编码下的门禁、ACK 和权限拒绝。测试使用临时 SQLite 和本机临时端口。
