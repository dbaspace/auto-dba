# KeePlus / auto-dba v1.12.214

相对 v1.12.213。资源配置增加服务管理。租户打开开关后，提交 DDL 要选择已授权的在用服务。DDL 版本管理展示服务名。发布门禁不看服务。

## 服务管理

- 资源配置下增加「服务管理」。可新建、查看、编辑、下线和删除，也可从已纳管集群同步 Deployment 和 Service。同步不调用 Kubernetes 写接口。
- 名称去掉末尾一次 `-v1` 后归并。名称或对象名以 `-v2` 结尾的不写入，已有的这类服务和运行位置在同步时删掉。以 `fe-` 开头、名称是 `fe`、以 `-fe` 结尾或中间有 `-fe-` 的对象不导入。
- 列表显示所属租户、已授权租户，分页前显示「共 N 条」，随名称和状态筛选变化。勾选后可批量授权、撤销、编辑和删除。行上不放删除，编辑里不再改运行位置。
- 可下载 CSV 或 JSON 模版再导入。同名跳过，不自动授权。新建、编辑、删除、同步、授权需在角色授权里单独勾，不自动勾给已有角色。

## DDL 选择服务

- 租户新建和编辑增加「提交 DDL 须选择服务」，默认关闭。是否出现服务项看所选库或实例的归属租户，不看提交人所在租户。
- 恰好一个归属租户打开时必选。可按名称过滤，支持全选和反选，下拉布局与数据源相同。同一逻辑 SHA 的后续提交必须是同一组服务。多个归属租户都打开时要拆单。
- 详情和 DDL 版本管理展示服务名。服务记录已删除时显示「服务已删除」。`GET /api/v1/gates/ddl-release` 不返回服务，`blocking` 不变。

元库执行后再重启后端：

```sql
ALTER TABLE tbl_tenants ADD COLUMN IF NOT EXISTS ddl_require_service INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tbl_issues ADD COLUMN IF NOT EXISTS biz_service_id TEXT NOT NULL DEFAULT '';
```

服务表和授权沿用启动时的迁移，以及已有的 `tbl_tenant_grants`。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.214 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
