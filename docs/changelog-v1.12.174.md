# KeePlus / auto-dba v1.12.174

相对 [v1.12.173](changelog-v1.12.173.md)。StarRocks 工单里的改表耗时改为等到 schema change 结束再记，执行时间保留毫秒。

## StarRocks DDL 耗时

- `ALTER TABLE` 在驱动返回后继续查 `SHOW ALTER TABLE COLUMN`，该表不再处于 `PENDING`、`WAITING_TXN`、`RUNNING`、`FINISHING` 才记结束时间。开始时间仍是执行前。
- 任务从进行中变为 `CANCELLED` 时，这条语句记失败。查不到 `SHOW ALTER` 时仍按驱动返回时刻记结束，不因此把工单打失败。
- MySQL 和 PostgreSQL 仍在语句返回时结束。
- 工单的开始、结束时间带毫秒。同一秒内完成的语句不再显示 0 毫秒。旧的秒级记录仍能解析。

没有表结构变更。请重启平台。

## 打包与发版

```bash
STAMP=v1.12.174 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。本次未改 Agent 协议，不必仅为本次重下发执行器。
