# KeePlus / auto-dba v1.12.200

相对 [v1.12.199](changelog-v1.12.199.md)。StarRocks 加复杂类型列时，不再要求 DEFAULT 和 NOT NULL。

## 工单

- StarRocks 的 `ALTER TABLE ... ADD COLUMN` 按列检查。`ARRAY`、`MAP`、`STRUCT`、`JSON`、`BITMAP`、`HLL`、`PERCENTILE` 不能写 DEFAULT 和 NOT NULL，这两条加列规则跳过它们。同一条语句里的普通列仍要 DEFAULT 和 NOT NULL。
- StarRocks 加列不再额外报建表用的「列必须拥有 DEFAULT」。其它引擎的加列检查不变。

请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。

## 打包与发版

```bash
STAMP=v1.12.200 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
