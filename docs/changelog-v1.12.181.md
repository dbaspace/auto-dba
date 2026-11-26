# KeePlus / auto-dba v1.12.181

相对 [v1.12.180](changelog-v1.12.180.md)。PostgreSQL 和 StarRocks 的 DML 在审核通过后确认目标表存在，缺表不能提交。

## 工单

- 静态规则通过后，对每条语句在目标库执行 `EXPLAIN`，不写入数据。PostgreSQL 返回 `42P01`，或 StarRocks 返回表不存在时，申请页检测、提交和执行前复核都不通过，原文带上表名和位置。
- 本机可直连的环境沿用工单执行地址。环境绑定了执行器时，把 `EXPLAIN` 交给该执行器，不从平台跨网直连。
- 连不上目标库，或环境未绑定执行器，不能提交。缺列、类型不匹配等其它 `EXPLAIN` 错误不拦截。
- MySQL / TiDB 仍走 goInception。分库分表、未选实例或库、DDL 保持原样。

远程 StarRocks 确认缺表须用本版包重下发 sql-agent。请重启平台。没有表结构变更。

## 打包与发版

```bash
STAMP=v1.12.181 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。
