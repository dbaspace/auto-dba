# KeePlus / auto-dba v1.12.172

相对 [v1.12.171](changelog-v1.12.171.md)。平台查询窗口的读查询超时改记在已登记库上，未填按 5 秒在库端停语句。

## 登记库读查询超时

- 已登记库增加「读查询超时(秒)」。填 0 或不填时按 5 秒执行，超过 120 秒时按 120 秒执行。新建、编辑和批量登记都可以填写，列表能看到当前值。
- 浏览器查询 PostgreSQL、MySQL、TiDB、OceanBase、StarRocks、ClickHouse 时，按该库的秒数设置库端语句超时。接口比这个时间多等 5 秒。
- PAT 查询仍用客户端访问授权上的语句超时。导出、工单、拉表和字段补全不读这个字段。

已有登记库升级后该列是 0，即默认 5 秒。需要更长的库请在登记库里调大。升级后在元数据库补上这一列再重启平台：

```sql
ALTER TABLE tbl_databases ADD COLUMN IF NOT EXISTS query_timeout_sec INTEGER NOT NULL DEFAULT 0;
```

## 打包与发版

```bash
STAMP=v1.12.172 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。本次未改 Agent 协议，不必仅为本次重下发执行器。请重启平台。
