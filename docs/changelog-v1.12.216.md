# KeePlus / auto-dba v1.12.216

相对 v1.12.215。DDL 版本管理可以按创建者筛选。

## DDL 版本管理

- 状态和刷新之间增加「创建者」。和工单号、状态同时生效，清空后恢复全部。
- 匹配测试单提交人，忽略大小写，按包含关系过滤。生产单提交人不参与这次搜索。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.216 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
