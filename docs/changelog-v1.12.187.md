# KeePlus / auto-dba v1.12.187

相对 [v1.12.186](changelog-v1.12.186.md)。CDC 批量修改的预览现在列出任务名和当前配置值。

## 同步

- 批量修改 Debezium 配置时，「将提交」列表显示每个任务的名称，以及该 key 的当前值。
- 已经是目标值而跳过的任务、失败原因仍按原来的方式显示。

请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。没有表结构变更。

## 打包与发版

```bash
STAMP=v1.12.187 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
