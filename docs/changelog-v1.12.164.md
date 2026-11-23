# KeePlus / auto-dba v1.12.164

相对 [v1.12.163](changelog-v1.12.163.md)。云资源申请改为分步页签；DNS 可以接管已有服务并在「服务」页查看；Kafka 建删 Topic 工单审批后自动执行。

## 云资源申请改为分步页签

- 云 PostgreSQL、MySQL、Redis、Kafka、云主机的「资源申请」打开页签，不再弹出创建框。
- PostgreSQL 五步：账号与计费、网络、规格、数据库账号、高级与确认。MySQL、Redis、云主机三步：账号与位置、规格与磁盘、管理员与确认。Kafka 三步：账号与位置、网络与磁盘、确认。
- 每步只校验本步；提交和询价仍走原来的工单与询价接口，字段和默认值不变。提交或取消后关闭页签并回到列表。
- 变配、扩容、重启、切换、参数、同步到平台和改绑仍用原来的弹框。云主机按钮的显示条件不变。

## DNS 服务

- DNS 管理新增「服务」：列出本平台已部署成功的服务，以及接管的已有服务。记录、域与范围仍在原页面维护。
- 集群部署可以选择「接管已有」：只登记名称、节点、监听和上游，不安装、不改写 Corefile。已属于其它服务的节点不能重复接管。
- 接管的服务可以解除登记，只删平台记录，不停进程、不动解析记录。本平台部署的服务仍在集群部署里维护。
- 首次部署就绪后记为已关联。之后升级失败，服务仍留在 DNS 管理里。节点按心跳 IP 或登记主机对应到解析库心跳。

## Kafka 工单自动执行

- 审批通过后自动执行 `create_topic` 和 `delete_topic`。建 Topic 带上分区、副本、清理策略和保留时间；已存在的 Topic 不会被改掉。
- 执行参数写在工单上。早期只有说明末行 `key=value` 的工单仍能解析并执行。
- 详情页展示 Topic 和建 Topic 参数。执行结果回写 Kafka 工单状态。

## 打包与发版

```bash
STAMP=v1.12.164 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。本次未改 Agent 协议，不必仅为本次重下发执行器。请在元数据库补齐下列列后重启平台：

```sql
ALTER TABLE tbl_db_deploy_nodes ADD COLUMN IF NOT EXISTS heartbeat_ip TEXT NOT NULL DEFAULT '';
```
