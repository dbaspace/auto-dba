# KeePlus / auto-dba v1.12.175

相对 [v1.12.174](changelog-v1.12.174.md)。StarRocks 工单的改表耗时改为该次 schema change 的 CreateTime 到 FinishTime。

## StarRocks DDL 耗时

- `ALTER TABLE` 执行前记下该表已有任务的最大 JobId。返回后只等 JobId 更大的那一条离开 `PENDING`、`WAITING_TXN`、`RUNNING`、`FINISHING`。
- 任务变为 `FINISHED` 后，工单开始、结束时间使用这一行的 `CreateTime`、`FinishTime`。更早的已完成任务不会把耗时记成 0。
- 新任务变为 `CANCELLED` 时，这条语句记失败。几次查询都没有更大的 JobId，或查不到 `SHOW ALTER` 时，仍按驱动返回时刻记结束。
- MySQL 和 PostgreSQL 仍在语句返回时结束。

没有表结构变更。请重启平台。异地工单在 sql-agent 里执行，须用本版包重下发 sql-agent，只重启平台不会改变已下发的执行器。

## 打包与发版

```bash
STAMP=v1.12.175 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。协议未变，但 sql-agent 的执行逻辑有变，须重下发 sql-agent。
