# KeePlus / auto-dba v1.12.192

相对 [v1.12.191](changelog-v1.12.191.md)。工单选数据源和库时按关键字匹配域名、实例名或库名。DML 里单独成行的 CTE 结束括号不再把后面的 UPDATE 拆掉。

## 工单

- DDL、DML、DQL、建库、权限申请里，数据源关键字命中域名或实例名即可。库名关键字只匹配库名，不再拿整句展示文案去匹配。
- `WITH ... UPDATE` 的 CTE 结束括号单独成行时，仍是一条语句，EXPLAIN 会带上后面的 UPDATE。
- 只有 CTE、后面没有 SELECT、INSERT、UPDATE、DELETE 的片段不送去 EXPLAIN。

请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。没有表结构变更。

## 打包与发版

```bash
STAMP=v1.12.192 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
