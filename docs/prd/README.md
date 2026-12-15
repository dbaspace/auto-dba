# KeePlus 产品需求文档

本文档按侧栏模块整理当前已交付能力，供产品、研发、测试和实施对照。它描述用户要完成的事和必须遵守的规则，不替代部署手册、操作手册和专项设计。

功能逐页说明见 [功能说明](../features.md)。日常操作见 [操作手册](../ops-manual.md)。

## 共同约束

- 查询、工单、同步、迁移的目标必须先在「资源配置」登记。未登记不能提交。
- DDL 是否要选服务，由库或实例归属租户的「提交 DDL 须选择服务」决定。服务在「服务管理」登记并授权。查询和 CMDB 不使用这个名称。
- 页面能否打开由当前租户成员的菜单决定；新建、编辑、删除、执行另要操作权限。
- 业务数据按租户隔离。跨租只通过成员加入、资源授权或平台管理员进入租户模式。
- 外部地址（Kafka、Debezium、海豚、对象存储等）未配置时，任务可以保存；真正执行或打开控制台时提示未配置，平台进程不因此退出。
- 审批人来自已登记库或实例。有名单时，所选审核人必须在名单内。

## 模块

| 模块 | 文档 |
|------|------|
| 仪表盘 | [01-dashboard.md](01-dashboard.md) |
| 数据查询 | [02-query.md](02-query.md) |
| 工单申请 | [03-tickets.md](03-tickets.md) |
| 同步与迁移 | [04-sync-migration.md](04-sync-migration.md) |
| 数据安全 | [05-data-safety.md](05-data-safety.md) |
| 诊断 | [06-diagnosis.md](06-diagnosis.md) |
| 告警与 AIOps | [07-alerts.md](07-alerts.md) |
| 容器管理 | [08-k8s.md](08-k8s.md) |
| 平台运维 | [09-platform-ops.md](09-platform-ops.md) |
| 云资源 | [10-cloud.md](10-cloud.md) |
| 用户权限与多租户 | [11-rbac-tenancy.md](11-rbac-tenancy.md) |
| CMDB | [12-cmdb.md](12-cmdb.md) |
| DNS | [13-dns.md](13-dns.md) |
| 资源配置 | [14-resources.md](14-resources.md) |
| 配置中心 | [15-config-center.md](15-config-center.md) |
