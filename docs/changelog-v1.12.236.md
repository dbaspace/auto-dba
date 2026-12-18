# KeePlus / auto-dba v1.12.236

相对 v1.12.235。生产 DDL 按语句片段核对测试工单，并可用关联度门槛。

## DDL 发布核对

- 提交生产 DDL 时按语句拆分，和测试工单逐条比对。无法安全拆分的引号、注释或语法会要求先拆开再测。
- 工作租户管理员可在关联策略里把最低关联度设为 50–100，默认 50。只作用于当前工作租户。
- 核对结果写入已有的 DDL 审计事件，不新增表。
- 关联策略接口改为 `/ddl-publication-policy`。`POST /ddl-match` 改为按发布语句预览。

本次未改 Agent 协议。一体包仍含本版构建的全部 Agent 二进制，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.236 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。本次没有元库表结构变更。
