# KeePlus / auto-dba v1.12.233

相对 v1.12.232。StarRocks FE 改为前台 systemd 服务加入集群，扩缩容工单改从专用审批人名单选择。

## StarRocks

- 从 FE 首次启动由 systemd 临时 drop-in 带上 Helper，确认 Join、Alive 后去掉临时配置，再 enable。日常启动命令只有 `start_fe.sh`。
- 平台管理员可对已登记 FE 点「修复服务」：备份并替换平台旧 unit 模板，执行 daemon-reload，不启停进程。非标准模板不覆盖。
- FE 初装和扩容会按目标版本检查并准备 JDK。本机已有合适 JDK 时优先使用；fe.conf 的 JAVA_HOME 与范围冲突时直接报错。BE 仍走原来的 JDK 流程。
- 扩缩容（加入、下线、取消 BE 下线）审批人从 `GET /sr-cluster/approvers` 选择，候选为 admin、全局审核白名单和 dba 租户活跃用户。转交使用同一范围。其他操作仍按主机配置加载审批人。

本次改了 Node Agent 的 FE 服务接口。使用初装、扩容或「修复服务」前，须用本版包重下发对应 Node Agent。

## 打包与发版

```bash
STAMP=v1.12.233 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。本次没有元库表结构变更。
