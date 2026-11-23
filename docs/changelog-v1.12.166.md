# KeePlus / auto-dba v1.12.166

相对 [v1.12.165](changelog-v1.12.165.md)。CDC 同步任务列表加快加载。新增同步表会按选择自动建表和 Routine Load，查看 DDL 与映射 KEY 一致。生产加表遇到 Kafka Connect rebalance 时会重试，并在审批后后台执行。

## CDC 同步任务列表

- 列表先返回摘要，描述按摘要缓存，实例一次批量补齐。
- 切回已打开的页签不重复请求；点刷新才重新加载。

## 新增同步表：自动建表

- 自动建表开关默认继承父任务。手动拨过后，再选父任务不会被打回关闭。
- 父任务没写这个字段时，按默认自动建表。
- 跳过建表会写明原因。预览失败停在 starrocks，可以从该步骤重试。
- 父任务已有同名目标时，先确认 StarRocks 表和 Routine Load 都在，缺任意一个就补建。
- 基本信息和工单详情展示目标端执行方式，加表任务展示本次执行结果。

## 查看 DDL

- 只保存改过的 SQL。KEY 列或分表设置变化后，旧预览作废。
- 自定义 DDL 的 KEY 与映射不一致时，使用自动生成的语句。
- 单表并入分表组后，清掉那张单表的 SQL 覆盖。
- 查看 DDL 标出是否为自定义 SQL，并带上目标库当前的 `SHOW CREATE TABLE`。

## 加表与 Kafka Connect rebalance

- Connect 返回 409，或 500/503 且响应含 rebalance 时，按 1、2、4、8、15、30 秒重试。
- 更新 connector 配置后等待其回到 RUNNING。同一个 Connect 地址上的加表串行执行。
- 审批后加表、移除表、删除任务改为后台按顺序执行，单个最长 10 分钟。
- 仍因 rebalance 失败时，30 秒后从 Debezium 步骤自动再试一次。列表可以批量重试失败的加表。
- 已卡在 Debezium 步骤的任务，上线本版后点重试即可从失败步骤续跑，不用重建任务。

## 打包与发版

```bash
STAMP=v1.12.166 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。本次未改 Agent 协议，不必仅为本次重下发执行器。请重启平台。
