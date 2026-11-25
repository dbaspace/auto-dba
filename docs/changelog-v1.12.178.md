# KeePlus / auto-dba v1.12.178

相对 [v1.12.177](changelog-v1.12.177.md)。DQL 导出打开「加密导出敏感字段」后，不再显示红色敏感提示。

## DQL 敏感列

- 检测到敏感列且开关关闭时，仍显示红底说明。
- 开关打开后，这段提示收起。审批和导出规则不变。

没有表结构变更。请重启平台。本次未改 sql-agent 行为。若异地导出尚未换成 v1.12.176 及以后的 sql-agent，仍须用本版包重下发，否则远程文件不会脱敏。

## 打包与发版

```bash
STAMP=v1.12.178 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。
