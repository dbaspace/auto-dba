# KeePlus / auto-dba v1.12.189

相对 [v1.12.188](changelog-v1.12.188.md)。StarRocks DDL 提交前按每个选中实例确认要改的表是否存在。

## 工单

- ALTER、DROP、TRUNCATE 和 CREATE ROUTINE LOAD 会到每个选中实例上确认目标表。缺表不能提交。CREATE TABLE 不要求表已经存在。同一脚本里先建出的表，后面的语句不再当成缺表。
- 语句里写的库名和所选库不一致时不能提交。
- PAUSE、RESUME、STOP ROUTINE LOAD 可以作为 DDL 提交，不查表。
- 勾选分库或分表时，仍只做语法和规范检查，不连库核对表是否存在。
- 检测页把已选的数据源一并送去核对，和提交时用的是同一批实例。

请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。没有表结构变更。

## 打包与发版

```bash
STAMP=v1.12.189 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
