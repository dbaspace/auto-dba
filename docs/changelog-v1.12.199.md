# KeePlus / auto-dba v1.12.199

相对 [v1.12.198](changelog-v1.12.198.md)。个人访问令牌执行查询时，用放行该库的成员租户取所属实例。

## 查询

- MCP 和 CLI 已经在某个已加入的租户里放行了库之后，取所属实例也用这个租户，不再只用访问授权上绑定的租户。库在「大数据」、授权在测试租户时，可以连上该库的 StarRocks 实例执行 `SHOW DATA`。浏览器查询页仍只看当前租户。库 id 和仍然唯一的库名解析不变。

请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。

## 打包与发版

```bash
STAMP=v1.12.199 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
