# 用已有 PAT 查询获批的主机日志

同一租户的同一用户可以继续使用自己的业务 PAT。申请时只引用内部编号，查询时只发送原凭证。每个日志源独立审批，其他 PAT 不继承。日志授权只允许读取和分析，不能修改文件、执行命令、浏览目录或导出原文。查询不会发送通知或保存报告。

本页只说明附加授权。先核对[启用条件、Agent 配置、日志时间索引和读取限制](pat-host-logs.md)。示例使用虚构编号和固定时间，需由有权人员另行确认实际配置。未配置策略时默认关闭。不要把令牌值、日志、检索词放进工单、配置、URL、错误记录或通知。

## 1. 准备待审策略

保持 `host_logs.policy_file` 原配置项。先让所有平台副本、工单和回收任务支持版本 2，混合版本期间暂停新申请和新策略分发。Agent 协议仍用版本 1，旧端口不开放日志服务。版本 1 平台策略只识别旧独立日志 PAT。版本 2 中 `rules` 保留旧令牌对应的规则，`bindings` 单独列出已有业务 PAT 的候选或已批准资源。只保留旧规则时使用版本 1。

管理员先核实本人、租户、业务 PAT 的内部 ID 和原始授权 ID、可见主机及清单，在受控只读文件中准备以下待审定义。每个令牌的每个策略编号和每个主机、日志源、目录组合都应唯一。空 `approval` 且无 `log_grant_id` 表示仅可预览。来源网段取原授权与日志授权的交集。

```json
{
  "version": 2,
  "audit_approved": true,
  "tls": {"ca":"/etc/example/ca.pem","cert":"/etc/example/controller.pem","key":"/etc/example/controller.key"},
  "rules": [],
  "bindings": [{
    "mode":"bind_host_log","policy_ref":"orders-read",
    "tenant_id":"tenant-demo","user_id":"user-demo","token_id":"pat-A","grant_id":"business-grant-A",
    "source_cidrs":"192.0.2.0/24","approval":"",
    "host_instance_id":"host-demo","agent_id":"agent-demo","source_id":"orders-app",
    "directory":"/var/log/example/orders","manifest":"m1","revision":"r1",
    "expires":"2027-01-01T00:00:00Z","complete":true,
    "endpoint":"https://192.0.2.10:9443","peer":"agent.example.invalid",
    "files":[
      {"name":"orders.log","file_id":"current","fields":["time","level","event","message"]},
      {"name":"errors.log","file_id":"errors","fields":["time","level","event"]}
    ]
  }]
}
```

## 2. 本人预览并提交

用具备客户端申请权限的本人交互式登录会话，在原授权明确绑定的租户内操作。禁止使用 PAT、代入会话、URL 参数或指定他人身份。两个请求均用 JSON，`Content-Type` 为 `application/json`。

先向 `POST /api/v1/client-access/host-log-preview` 提交以下内容。`days` 可省略，默认 90 天。

```json
{"token_id":"pat-A","policy_ref":"orders-read","days":2}
```

核对 `data.resource` 中的主机、目录、文件和字段，确认 `base_source_cidrs`、日志来源、审批人及预计到期日。预览只返回本人获准申请的范围，不返回凭证或证书。实际期限从提交时间起算，受申请天数（1 至 90 天）、原 PAT、原授权、资源策略和 Agent 本地期限共同限制。长期业务授权不会使日志权限永久有效。

向 `POST /api/v1/client-access/apply` 提交相同的编号和天数。复制本次预览的 `data.preview_version` 和 `data.approval_assignees`，以下占位值不可直接提交。申请原因只选“故障排查”“性能分析”“安全审计”或“运行巡检”，避免工单存入日志内容。不可混用 `host_log`、`confirm_personal_delivery`、自定义来源、权限或签发字段，传 `false` 同样拒绝。

```json
{
  "mode":"bind_host_log","token_id":"pat-A","policy_ref":"orders-read","days":2,
  "reason":"故障排查","preview_version":"replace-with-preview-version",
  "approval_assignees":["reviewer-demo"]
}
```

审核人用本人登录会话调用 `GET /api/v1/tickets/<工单 ID>`，核对 `data.exec.resource` 的范围、两组来源和截止时间。每一级同意时向 `PUT /api/v1/tickets/<工单 ID>/approve` 提交 `{"expected_stage":0,"expected_resource_version":"已核对的资源版本"}`。级别取 `data.exec.flow.current`，版本取 `data.exec.resource_version`。旧页面沿用独立签发文案，缺少资源版本的同意操作将被拒绝。具体授权以接口返回为准。工单仅保留必要编号、指纹及审批信息，物理资源映射按需从策略读取。范围、来源、原授权或审批配置变更后重新预览。申请参数错误返回 400，无权限返回 403，重复、资源不可用或版本变化返回 409。拒绝、取消和重复终审不会增加可用授权。

## 3. 终审后关联策略

终审成功只写附加授权和审批结果，保持原 PAT 的值、权限、有效期和配额。没有签发、补签、凭证交付或超时吊销。示例响应如下。

```json
{
  "approval":"issue-001",
  "data":{"mode":"bind_host_log","grant_id":"business-grant-A","token_id":"pat-A",
          "log_grant_id":"log-binding-issue-001","expires_at":"2026-12-31T00:00:00Z"},
  "message":"日志授权已批准，待管理员关联已审核的策略"
}
```

策略管理员在原条目中将 `approval` 改为返回的工单 ID，另加 `"log_grant_id":"log-binding-issue-001"`。保留 `grant_id` 和其余已审批字段，原子替换配置并核对所有副本。缺少任一关联、审批失效或定义指纹变化均拒绝。需要调整范围时，先撤销旧授权，再以新定义重新申请。查询接口本身不会创建或改变绑定。

## 4. 查询、撤权与回退

沿用[查询正文和报告说明](pat-host-logs.md#查询示例)，只在 HTTPS 的 `Authorization` 头传 `Bearer <原业务 PAT>`。`POST /api/v1/query/host-logs` 必填主机、日志源、绝对目录。省略 `file_names` 仅读取批准清单的全部文件，指定时只读选中文件，不扫描目录。省略时间时只分析最近 24 小时，显式时段同时给出带时区的 `from` 和 `to`，最长 24 小时，左闭右开。没有可信时间定位不读取正文。大文件受字节、时段、并发和负载限制。核对报告的实际覆盖范围和缺口，局部结果不能外推至全天。

| 日志查询状态 | 处理方式 |
| --- | --- |
| 400 / 413 | 检查严格参数、指定目录、时间窗和大小，不附带授权编号或其他操作 |
| 401 / 403 | 核实原凭证、两个授权、租户、来源、机器通道及审批状态 |
| 404 | 目标或指定文件不可用，不探测其他路径 |
| 429 | 等待独立日志限额恢复，不占用 SQL 查询名额 |
| 503 / 504 | 配置、Agent、审计、超时或取消导致查询未完成，不返回分析内容或自动改用其他凭证 |

只撤销这份日志授权时，由管理员用现有 `DELETE /api/v1/client-access/grants/log-binding-issue-001` 停用对应 `log_grant_id`，再移除策略条目并检查各副本和在途请求。误选原 `grant_id` 会影响业务。原 PAT 吊销或原授权失效时其日志能力同时失效，换发须另行审批。单令牌泄露会影响其所有已获准用途。

回退时先停新申请，处理在途工单，逐一撤销附加授权，确认所有副本停止读取且无在途结果，再恢复只含旧规则的版本 1 文件。须保留历史工单的兼容读取能力，未排除旧版本误补签风险前禁止直接降级。无需修改历史凭证或数据库结构。真实配置、部署、授权、撤权和主机检查均需分别获准。
