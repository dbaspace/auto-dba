# KeePlus / auto-dba v1.12.184

相对 [v1.12.183](changelog-v1.12.183.md)。新建和编辑租户可以指定租户管理员。数据导出的 DBA、安全审批人改到敏感数据脱敏里配置。

## 租户

- 新建租户可以选首位租户管理员。不选时由创建者担任。选了其他人时，创建者仍是该租户管理员。用户不存在时不创建租户。
- 编辑租户可以改当前管理员，可多选。清空后列表显示为「-」。不传该字段时，成员不变。
- 租户列表展示当前管理员。

## 数据导出

- 「配置中心 → 基础设置 → 敏感数据脱敏 → 导出审批人」维护 DBA 审批人和安全审批人。两份名单分开保存。
- 导出单需要这两关时，只能从对应名单里选人。名单为空或所选用户不在名单中时，不能提交。
- DBA 关和安全关只由对应名单里的人审批。这两关的待办和工单列表不限当前租户。转交审核人也必须仍在当前这一关的名单里。
- 不走这两关的导出单，审批方式不变。

请在元数据库执行下面的语句后重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。

```sql
CREATE TABLE IF NOT EXISTS tbl_dql_approval_settings (
  id TEXT PRIMARY KEY,
  dba_approvers TEXT NOT NULL DEFAULT '',
  security_approvers TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
```

## 打包与发版

```bash
STAMP=v1.12.184 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
