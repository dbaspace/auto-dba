# KeePlus / auto-dba v1.12.231

相对 v1.12.230。StarRocks 生产投票 FE 从 3 缩到 2 不再要求事先登记演练记录。

## StarRocks

- 去掉全局参数 `sr_two_voter_validations`。执行时核对三台投票 FE 的运行版本明确且一致，安装包版本与运行版本不必逐字相等。
- 提交预检仍可带警告提交审批。执行前复检成员、版本、Agent 和服务单元；审批后这些绑定发生变化必须重新申请。
- 日志位置差异不阻止专项下线。离线成员、版本不明、目标不是可下线的 Follower 时，执行仍然失败。
- 工单详情展示提交时的 FE 运行版本，不再展示演练报告编号。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.231 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。本次没有元库表结构变更。
