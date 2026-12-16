# KeePlus / auto-dba v1.12.220

相对 v1.12.219。DDL 版本管理可以配置生产库映射、关联生产工单，并从测试单逐库创建生产工单。

## DDL 版本管理

- 对照页记录映射、关联、解除和建单操作，填写原因后保存。
- 有 DDL 申请权限的测试提交人或管理员，可按测试单的目标库创建生产工单。同一来源和目标已有在途或成功单时拒绝重复创建。
- 新建或修订已绑定服务的 DDL 时记下服务名称。既有工单不回填已经丢失的名称。
- 发布门禁仍用原来的比对，页面上的确认和归档不改变门禁结果。

## 结构迁移

- PostgreSQL 建表或补差异时，遇到 `NOT VALID` 或 `NO INHERIT` 的非空约束不再自动生成语句，改为提示人工处理。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.220 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。元库启动时会创建 `tbl_ddl_release_events`。已有库可先执行文末 SQL，再重启。

```sql
CREATE TABLE IF NOT EXISTS tbl_ddl_release_events (
  seq BIGSERIAL PRIMARY KEY,
  tenant_id TEXT NOT NULL,
  test_id TEXT NOT NULL,
  payload TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ddl_release_events_scope ON tbl_ddl_release_events(tenant_id, test_id, seq);
```
