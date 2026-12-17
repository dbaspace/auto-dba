# KeePlus / auto-dba v1.12.222

相对 v1.12.221。CDC 源表加列改为在现有 StarRocks Routine Load 上原地更新映射。DDL 版本看板按当前用户可见的工单对照，并按工单分批读取 SQL 与执行记录。

## CDC 加列

- 已有 Routine Load 的加列任务先暂停作业，再给目标表加列、改 COLUMNS 映射并恢复。不停止重建作业，不改订阅和位点。
- 原先手动暂停的作业保持暂停。暂停结果不明、位点过期或映射对不上时不自动恢复。
- 详情里的重试会跳过已完成的作业，只继续未完成的。说明见 [cdc-alter-routine-load.md](cdc-alter-routine-load.md)。

## DDL 版本管理

- 看板只展示当前用户能看到的工单，并带出工单状态。
- 对照用的 SQL、执行记录和库修订按工单分批读取，避免一次装入全部脚本。
- `tbl_db_revisions` 增加 `(issue_id, tenant_id)` 索引，加快按工单回看修订。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.222 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。已有元库若跳过启动迁移，可先执行：

```sql
CREATE INDEX IF NOT EXISTS idx_db_revisions_issue ON tbl_db_revisions(issue_id, tenant_id);
```
