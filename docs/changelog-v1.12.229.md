# KeePlus / auto-dba v1.12.229

相对 v1.12.228。StarRocks 生产投票 FE 默认仍须保持奇数。仅经过专项审批，才允许把 3 个投票成员永久缩成 2 个。

## StarRocks

- 集群详情对非 Leader、非平台入口的 Follower 提供「下线」。三个投票成员须在线且 Version 完全一致。
- 管理员先在全局参数 `sr_two_voter_validations` 登记该集群的实际 Version 和演练报告编号。页面须确认风险、流量和集群名。
- 审批后在集群锁内再次核对，再移出成员、停止服务并同步登记。失败后须从原专项工单重新审批，不能直接重试。
- 降级期间禁止继续减少、停机、维护或重启投票 FE，也禁止集群滚动升级。恢复多数派后再加入 Follower。
- 普通工单入口不再接受直接提交集群工单，须从集群工作台预检后提交。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.229 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。本次没有元库表结构变更。
