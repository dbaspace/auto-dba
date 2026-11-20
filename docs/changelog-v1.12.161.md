# KeePlus / auto-dba v1.12.161

相对 [v1.12.160](changelog-v1.12.160.md)。源表加列按目标 StarRocks 表缺的字段补差异，确认页可以编辑迁移 SQL。

## CDC 源表加列

- 确认页不再套用加表的「待加表」判断。已同步的表正是要补字段的表，多个父任务时按各自目标表缺的列计算，只跳过目标表已齐或未同步该表的父任务。
- 字段差异对每个选中的父任务分别对比。确认页和提交只补该父任务目标表缺的列。
- 迁移 SQL 按父任务生成，可以修改。自动执行时按修改后的 SQL 执行；未修改的仍在审批后按目标端实际结构重新生成。暂停或停止 Routine Load 失败只记告警，列已存在则跳过 ALTER。
- 重建 Routine Load 的列清单包含目标表已有列，避免手动执行时丢掉原有列。
- 分表组里只有部分源表才有的列会标出缺列的表，默认不勾选且不能勾选。
- 待补字段的 StarRocks 类型可以改。`numeric(p,s)` 映射为 `DECIMAL(p,s)`，`varchar(n)` 映射为 `VARCHAR(n)`，`bytea` 映射为 `VARBINARY`。
- 加列任务重建 Routine Load 的位点默认改为 `OFFSET_END`。选 `OFFSET_BEGINNING` 时提示会全量回放。初始化和新增同步表仍从 `OFFSET_BEGINNING` 消费。
- 确认页按暂停、停止、ALTER、重建分步展示并可逐步复制。新列只对后续 CDC 变更生效，不回填存量。

## 打包与发版

```bash
STAMP=v1.12.161 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。本次未改 Agent 协议，不必仅为本次重下发执行器。加列的对比、SQL 生成和自动执行都在平台侧，请重启平台。
