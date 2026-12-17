# KeePlus / auto-dba v1.12.232

相对 v1.12.231。StarRocks 添加 Follower 时核对当前多数派；日志落后只提示，不阻止扩容。

## StarRocks

- 页面预检、提交工单和执行 ADD FOLLOWER 前，检查实时成员、唯一在线 Leader、当前多数派和扩容后的投票成员数。尚未加入的新节点不计入当前多数派。
- 日志位置缺失或落后只作提示，不阻止扩容。Agent 探活与环境预检只访问目标主机。
- 启动后通过 `SHOW PROC '/frontends'` 确认目标为 FOLLOWER，且 Join、Alive 均为 true，集群仍有唯一在线 Leader 和多数派。最多等待 3 分钟。日志差值写入步骤详情，不等待各节点日志位置相等。
- 集群详情复用实时刷新。同一 Leader 的日志位置连续增长而 Follower 位置不变时，显示「回放未推进」。该提示只留在当前页面，刷新浏览器后重新采样。
- Observer 扩容、重启和维护恢复仍走原来的检查。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.232 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。本次没有元库表结构变更。
