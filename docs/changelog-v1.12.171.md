# KeePlus / auto-dba v1.12.171

相对 [v1.12.170](changelog-v1.12.170.md)。PAT 授权查询不再读到未授权的库，并按用户限制同时查询数和语句超时。浏览器查询不变。

## PAT 查询

- 拒绝 `SHOW DATABASES` 和 `SHOW SCHEMAS`。MySQL、TiDB、StarRocks、OceanBase、ClickHouse 上，表名指向当前登记库以外的库时拒绝。`information_schema` 和当前库仍可查。PostgreSQL 仍连接登记库，不拦截 schema。
- 客户端访问授权可按用户填写同时查询数和语句超时。填 0 或不填时，同时查询默认 2 条，语句超时默认 18 秒。超时超过 120 秒时按 120 秒执行。
- 超出该用户的在途数时返回「查询过于频繁」。用户把同时查询调到 8 以上时，按他自己的数放行。
- 语句超时在库端生效：PostgreSQL 用 `statement_timeout`，MySQL、TiDB、OceanBase 用 `max_execution_time`，StarRocks 用 `query_timeout`，ClickHouse 在请求上带同样的执行时间。设置失败则拒绝这次查询。

已有授权不用逐个修改。升级后在元数据库补上两列再重启平台：

```sql
ALTER TABLE tbl_client_access_grants ADD COLUMN IF NOT EXISTS query_concurrency INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tbl_client_access_grants ADD COLUMN IF NOT EXISTS query_timeout_sec INTEGER NOT NULL DEFAULT 0;
```

## 打包与发版

```bash
STAMP=v1.12.171 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。本次未改 Agent 协议，不必仅为本次重下发执行器。请重启平台。
