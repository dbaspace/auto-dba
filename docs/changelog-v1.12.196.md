# KeePlus / auto-dba v1.12.196

相对 [v1.12.195](changelog-v1.12.195.md)。DDL、DML、DQL 和闪回可以绑定审核人模版。PostgreSQL DDL 提交前确认目标表。

## 工单与配置

- 配置中心新增「审核人模版」。模版只写第一级库审核人之后的自定义级别。可按工单类型绑在租户、实例或已登记库上，库优先于实例、实例优先于租户。
- 所选目标的模版不一致时不能提交。没绑模版时仍只走原来的一级审核人。提交时把流程快照写在工单上，后面改模版不影响已提交的单。
- DQL 导出前可以先看 1 行数据。这次预览不改工单，也不覆盖已经生成的导出文件。
- PostgreSQL 的 ALTER、DROP、TRUNCATE 在提交前按每个选中实例确认目标表。`public.tbl` 里的 public 是 schema，不拿来和所选库名比较。CREATE TABLE 不要求表已经存在。勾选分库或分表时仍跳过这次连库核对。

请重启平台。启动时会补齐审核人模版相关表和列。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。

## 打包与发版

```bash
STAMP=v1.12.196 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
