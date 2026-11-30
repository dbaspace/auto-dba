# KeePlus / auto-dba v1.12.186

相对 [v1.12.185](changelog-v1.12.185.md)。CDC 列表可以批量修改多个初始化任务的 Debezium 配置。

## 同步

- 勾选初始化任务后，可以批量新增、修改或删除配置项。一次最多 128 个任务。
- 连接地址、库名、槽、publication、topic 前缀和表范围这些属于单个任务的 key 不能批量改。密码类 key 只显示掩码。
- 已经是目标值的任务会跳过，不进工单。需要审核时，每个要改的任务单独生成一条配置变更，审核通过后按任务执行。
- 执行时只改指定 key，并记下配置版本。不重建复制槽、publication 或初始化链路。任务未暂停时重启已改的 Connector；已暂停时只保存，恢复或手动重启后生效。

请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。没有表结构变更。

## 打包与发版

```bash
STAMP=v1.12.186 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
