# KeePlus / auto-dba v1.12.234

相对 v1.12.233。StarRocks 按实际 FE 成员对齐已登记集群，逻辑库可按服务维护关联，CDC 可导入 Debezium 配置。

## StarRocks

- 登记和再次对齐时读取实际 FE 成员，保存集群身份 `sr_identity`。有进行中的变更或工单时不覆盖登记。身份变化时归档旧登记及节点，历史配置仍保留。
- 集群详情可查看 FE 成员，并检查节点 JDK。Node Agent 新增 `GET /v1/sr/fe/inspect`，只返回安装目录、来源和 JDK 版本，不回传进程环境。
- 须用本版包重下发 node-agent 后，FE 巡检才可用。其它 Agent 协议未改。

## 逻辑库与 CDC

- 逻辑库按所选服务维护关联，用 revision 防并发覆盖。关联只改选中的服务。
- Debezium 配置可从 Key/Value 或扁平 JSON 导入，重复键会先提示修正。

## 打包与发版

```bash
STAMP=v1.12.234 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。已有元库执行下面语句后重启或刷新。

```sql
ALTER TABLE tbl_sr_clusters ADD COLUMN IF NOT EXISTS sr_identity TEXT NOT NULL DEFAULT '';
```
