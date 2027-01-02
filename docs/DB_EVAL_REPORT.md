# setting 索引与三库资源查询评估

**保留两个 vault 组合索引。** 旧的 `idx_setting_id_path`、`idx_setting_id_path_hash` 以主键 id 开头，按 id 查已有主键，按 vault 查有新索引。若生产查询无独立依赖，可单独迁移删除旧索引以节省空间。写入收益因数据库而异。本次只在临时表上删除旧索引。

## 存量表实测

Go 1.26.12，Linux amd64，i7-14650HX。每轮三份相同数据，各含单 vault 的 setting、note 各 10,000 行。依次测试仅旧索引、旧索引加两个 vault 索引、增加后再移除两个旧索引，其他索引保持一致。MySQL 字符列索引前缀为 191。下表为 5 轮中位数，写入三列值依次对应上述三组。

| 数据库 | 建 path / hash (ms) | 加新表 / 索引增量 (KiB) | 移除旧索引节省 (KiB) | 单条 (µs) | 每批 100 条 (ms) |
|---|---:|---:|---:|---:|---:|
| SQLite (glebarez/sqlite 1.11.0) | 4.228 / 5.783 | 0 / 568 | 668 | 64.41 → 78.25 → 70.59 | 1.191 → 1.572 → 1.430 |
| MySQL 8.4.13 | 152.7 / 114.9 | 0 / 880 | 736 | 8669 → 9083 → 8537 | 11.506 → 11.927 → 11.569 |
| PostgreSQL 16.16 | 10.20 / 14.08 | 0 / 1008 | 1008 | 3643 → 3434 → 3576 | 4.485 → 4.570 → 5.014 |

每组单条插入 200 次、批量插入 20 次，取每次 GORM Create 含提交的均值，排除造数、统计和文件写入。相对新旧并存，移除旧索引后批写中位耗时在 SQLite、MySQL 分别下降 9.0%、3.0%，PG 上升 9.7%。各组顺序固定，包含提交抖动。空间在写入前按 SQLite dbstat、MySQL ANALYZE TABLE 后的 DATA_LENGTH / INDEX_LENGTH（分配估值）、PG pg_relation_size / pg_indexes_size 计，不含日志。索引占用减少不代表数据库文件立即缩小。

## PostgreSQL 执行计划

ANALYZE 后回放实际 SQL 和绑定参数，执行 `EXPLAIN (ANALYZE, BUFFERS)`。下表为 setting 热缓存执行时间及顶层 shared hit，均为旧 → 加新。

| 查询 | 计划变化 | ms | hit |
|---|---|---:|---:|
| GetResourceHeads 单路径 | Seq Scan → 双 Bitmap Index Scan + BitmapOr | 0.749 → 0.032 | 181 → 5 |
| 32 路 | 两次 Seq Scan → 两支 Nested Loop + Index Scan | 1.772 → 0.160 | 362 → 192 |
| 200 路 | 两支 Hash Join + Seq Scan，未变 | 4.955 → 4.660 | 362 → 362 |
| vault + path，First | Seq Scan → 新 path 索引 | 0.550 → 0.018 | 181 → 3 |
| GetByPathHash | 旧 hash 索引再过滤 vault → 新 hash 索引 | 0.150 → 0.021 | 51 → 3 |

note 对照组在 1 / 32 / 200 路也分别为 BitmapOr、索引嵌套循环、哈希连接全扫。单查 OR 可用索引，varchar 转 `::text` 仍在 Index Cond 内，vault 参数为 bigint。单查 SQL 保持原样。

## PostgreSQL 批查优化

将动态 VALUES 改为两个绑定数组和 `unnest ... WITH ORDINALITY`，保留单条 SQL、原生比较和按输入位置判重。默认 pgx 在本次运行前 5 次使用定制计划，后续复用通用计划。PG 16 的 `EXPLAIN (GENERIC_PLAN)` 显示，200 路在原 SQL 中走两次全扫，新 SQL 中走两支嵌套循环及 vault 组合索引。上表中的带值定制计划仍可能全扫，冷连接和禁用预编译的环境需单独评估。

10,000 条 setting，仅保留 vault 路径及哈希组合索引。每组 5 轮，每轮 30 次取均值后报中位数。包含本机数据库往返与每条 1 KiB 内容的版本计算。

| 每次读取 | 原 VALUES (ms) | 数组 (ms) |
|---|---:|---:|
| 32 路 | 0.703 | 0.792 |
| 100 路 | 3.175 | 1.846 |
| 200 路 | 8.039 | 3.384 |
| 200 路拆成 7 次，最多 32 路 | 5.244 | 4.868 |

200 路单次耗时下降约 58%，32 路本轮慢约 13%。不在客户端拆分 200 路查询，避免额外往返及跨语句快照差异。

## 复现

在专用测试库上设置本机测试口令变量 `FNS_TEST_PASSWORD` 后运行。未设对应 DSN 时跳过该外部库。用 Go overlay 仅替换查询实现，在同一个基准下复测原 SQL。

```sh
export FNS_TEST_PG_DSN="host=127.0.0.1 port=15432 user=fns password=$FNS_TEST_PASSWORD dbname=fns_test sslmode=disable"
export FNS_TEST_MYSQL_DSN="fns:$FNS_TEST_PASSWORD@tcp(127.0.0.1:13306)/fns_test?charset=utf8mb4&parseTime=True&loc=Local"
export FNS_TEST_POSTGRES="$FNS_TEST_PG_DSN" FNS_TEST_MYSQL="$FNS_TEST_MYSQL_DSN"
go test -v -count=1 -run '^TestThreeDBEval$' ./internal/dao
go test -v -count=5 -run '^$' -bench '^BenchmarkThreeDBEval$' -benchtime=1x ./internal/dao
tmp=$(mktemp -d)
git show fd5c6eaa:internal/dao/resource_heads.go > "$tmp/before.go"
printf '{"Replace":{"internal/dao/resource_heads.go":"%s/before.go"}}\n' "$tmp" > "$tmp/before.json"
go test -overlay="$tmp/before.json" -v -count=5 -run '^$' -bench '^BenchmarkPostgresHeadBatch$' -benchtime=30x ./internal/dao
go test -v -count=5 -run '^$' -bench '^BenchmarkPostgresHeadBatch$' -benchtime=30x ./internal/dao
go test -race -count=1 ./internal/dao/...
```

三库 12 组均通过。两个 UID 在同路径写不同时间戳，建表、插入后重复 AutoMigrate，核对四类资源单查与 200 路批查的版本、跨 vault 隔离、删除、缺失、特殊字符、重复输入和哈希碰撞。SQLite 使用临时文件，PG 新建独立 schema。外部库预绑定 DAO 租户连接，MySQL 使用独立表前缀，未验证 CREATE DATABASE 和生产分库路由。测试结束清理本次创建的对象。
