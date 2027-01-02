# setting 索引评估与三库复现

**建议保留两个 vault 组合索引。** 旧的 `idx_setting_id_path`、`idx_setting_id_path_hash` 以主键 id 开头，按 id 查已有主键，按 vault 查有新索引。确认生产查询无独立依赖后，建议在单独迁移中移除这两个旧索引。本次未删除存量索引，未测删除后的写入收益。

## 实测

Go 1.26.12，Linux amd64，i7-14650HX。每轮两份相同数据，各含单 vault 的 setting、note 各 10,000 行。先测旧索引，再测保留旧索引并依次建 `idx_setting_vault_path`、`idx_setting_vault_path_hash`，其他索引保持一致。MySQL 字符列索引前缀为 191。下表为 5 轮中位数。

| 数据库 | 建 path / hash (ms) | 表 / 索引增量 (KiB) | 单条旧 → 加新 (µs) | 每批 100 条旧 → 加新 (ms) |
|---|---:|---:|---:|---:|
| SQLite (glebarez/sqlite 1.11.0) | 4.245 / 5.654 | 0 / 568 | 66.91 → 80.64 (+20.5%) | 1.147 → 1.665 (+45.2%) |
| MySQL 8.4.13 | 146.4 / 113.0 | 0 / 880 | 8114 → 8727 (+7.6%) | 11.518 → 11.476 (−0.4%) |
| PostgreSQL 16.16 | 10.35 / 14.09 | 0 / 1008 | 3667 → 3447 (−6.0%) | 4.433 → 4.918 (+10.9%) |

每轮先单条插入 200 次，再批量插入 20 次，取每次 GORM Create 含提交的均值，排除造数、统计和文件写入。MySQL 批写和 PG 单写有双向波动，不能据此认定加索引提速。空间在写入前按 SQLite dbstat、MySQL ANALYZE TABLE 后的 DATA_LENGTH / INDEX_LENGTH（分配估值）、PG pg_relation_size / pg_indexes_size 计，不含日志。

## PostgreSQL 执行计划

ANALYZE 后回放实际 SQL 和绑定参数，执行 `EXPLAIN (ANALYZE, BUFFERS)`。下表为 setting 热缓存执行时间及顶层 shared hit，均为旧 → 加新。

| 查询 | 计划变化 | ms | hit |
|---|---|---:|---:|
| GetResourceHeads 单路径 | Seq Scan → 双 Bitmap Index Scan + BitmapOr | 0.717 → 0.035 | 181 → 5 |
| 32 路 | 两次 Seq Scan → 两支 Nested Loop + Index Scan | 1.810 → 0.158 | 362 → 192 |
| 200 路 | 两支 Hash Join + Seq Scan，未变 | 4.939 → 4.988 | 362 → 362 |
| vault + path，First | Seq Scan → 新 path 索引 | 0.574 → 0.025 | 181 → 3 |
| GetByPathHash | 旧 hash 索引再过滤 vault → 新 hash 索引 | 0.151 → 0.021 | 51 → 3 |

note 对照组在 1 / 32 / 200 路也分别为 BitmapOr、索引嵌套循环、哈希连接全扫。单查 OR 可用索引，计划中的 varchar 转 `::text` 仍在 Index Cond 内，vault 参数为 bigint。200 路已拆成 UNION ALL，两个分支仍选择全扫。**暂不改写单查 SQL**。若大批次是热点，建议用实际 vault 分布对比 32 路分批的端到端延迟，计入额外往返。

## 复现

在专用测试库上设置本机测试口令变量 `FNS_TEST_PASSWORD` 后运行。未设对应 DSN 时跳过该外部库。

```sh
export FNS_TEST_PG_DSN="host=127.0.0.1 port=15432 user=fns password=$FNS_TEST_PASSWORD dbname=fns_test sslmode=disable"
export FNS_TEST_MYSQL_DSN="fns:$FNS_TEST_PASSWORD@tcp(127.0.0.1:13306)/fns_test?charset=utf8mb4&parseTime=True&loc=Local"
go test -v -count=1 -run '^TestThreeDBEval$' ./internal/dao
go test -v -count=5 -run '^$' -bench '^BenchmarkThreeDBEval$' -benchtime=1x ./internal/dao
go test -race -count=1 ./internal/dao/...
```

三库 12 组均通过。两个 UID 在同路径写不同时间戳，建表、插入后重复 AutoMigrate，核对 setting、note、file、folder 单查与批查的版本、跨 vault 隔离、删除、缺失、重复输入与歧义。SQLite 使用临时文件，PG 新建独立 schema。外部库预绑定 DAO 租户连接，MySQL 账号仅有 fns_test 库内权限，使用独立表前缀，未验证 CREATE DATABASE 和生产分库路由。测试结束清理本次创建的对象。
