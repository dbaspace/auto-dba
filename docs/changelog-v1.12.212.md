# KeePlus / auto-dba v1.12.212

相对 v1.12.211。Git / Harness 可以用只读接口按 SQL 版本问这一版能不能过。页面上的 DDL 上线对照仍然只展示，不拦截发布。

## 门禁

- `GET /api/v1/gates/ddl-release` 和 `GET /api/v1/gates/tickets/:ticket_no` 只读，不改工单，不返回 SQL 正文。令牌写在 Nacos 或本地 YAML 的 `gate.token`，请求头 `X-Gate-Token`。个人访问令牌不能调用。留空一律 401。
- 只传当前版本号、不带工单号、逻辑 SHA 或库时，表示这一版无 DDL，放行。版本号和检查范围都没有则挡住。带了 DDL 范围时，版本号不能把未提交改成通过。
- 合并前传 `expect=approved`，未审、驳回或工单不存在则挡住，已审但生产未执行不挡。发布不传 `expect`，未提交、已提交未执行、部分执行挡住；已执行和历史已执行不挡。
- 子仓在已有的 Harness 门禁里 run，用工单号和版本号对应那一次变更。调用说明见 [gate-release.md](gate-release.md)。

请重启平台。启动时会补齐 `tbl_gate_call_audits`。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。

## 打包与发版

```bash
STAMP=v1.12.212 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
