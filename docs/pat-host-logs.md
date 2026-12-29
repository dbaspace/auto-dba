# PAT 查询指定目录的主机日志

这项能力默认关闭。只读 Agent 在目标 Linux 主机解析已获授权的日志。平台只接收文件别名、时间、级别、事件码和受限统计。没有目录浏览、原文下载、执行命令、自动修复、持续跟踪或保存分析的接口。现有普通 PAT、CLI、MCP 和旧 Agent 端口不需要改动。

已有业务 PAT 时，可[为指定令牌单独申请日志读取权限](pat-host-log-binding.md)。下文的独立签发流程继续支持旧用法，两种授权相互隔离。

## 启用条件

1. 先确认全部服务副本均能识别并隔离 `host_log.read`。混合版本期间禁止签发。主机、平台 Agent 必须属于同一租户，Agent 必须有且仅有一个对应的 `host:<主机 ID>` 标签。主机可见性、成员关系、来源网段及机器通道开关仍生效。
2. 确认有已批准的只读日志清单、来源可验证的时间索引或不可变时间分段、时区及字段模板。每次更新都由运维记录责任人、审批号、有效期、版本和变更时间。禁止通过此次查询扫描目录或生成索引。无法分离租户、无法在读正文前确定时段、时间信息仅在日志行内时，禁止开放对应文件。
3. 核准审计字段及留存期限。确认反向代理、网关、调用工具及监控均关闭请求和响应正文、查询串、请求头采集、磁盘缓冲、调试采样、跟踪和缓存。不得将内容交给机器人、外部模型或私自持久化。使用直接 HTTPS 或可信的 TLS 终止代理。后者必须覆盖客户端提供的转发头，传入真实来源和 `X-Forwarded-Proto: https`。无法核实时保持关闭。
4. 单台主机仅运行一个专用读取进程，使用独立非 root 账号、独立双向 TLS 证书及受限内网地址。要求支持 `openat2` 和 `faccessat2`，日志所在目录、父目录、文件、索引及配置均不得由读取账号写入。使用可信只读挂载，禁止可变父目录、可写共享目录和不受信挂载。两端配置与证书文件须置于日志目录以外的受控位置。配置要求绝对路径、常规文件、不可组写或其他用户写，最多 1 MiB。
5. 仅允许授权的调用者接收结果。所有示例值均为虚构，不能直接用于生产。部署、配置变更、发放令牌和访问真实主机需要单独授权。

## 旧版独立日志 PAT 的申请和签发

沿用 `/api/v1/client-access` 下的现有接口。管理、申请、审批、签发均使用本人获准的交互式身份，不能用日志 PAT 执行。

- 管理员在 `POST /grants` 明确提供 `user_id`、`tenant_id`、`source_cidrs`、有效的 `expires_at` 或 `days` 及唯一范围 `"scopes":"host_log.read"`。不填写跨租户授权。本人在对应租户调用 `POST /pats`，同时指定 `"host_log_grant_id":"grant-demo"`、`"scopes":"host_log.read"`，可指定名称和天数。有效期不会超过授权。补签也必须指定原日志授权。
- 工单先调用 `GET /apply-options?host_log=true`，核对审批人、预览范围和本人收件渠道。仅在渠道和凭证交付已获授权时，`POST /apply` 传 `"host_log":true` 和 `"confirm_personal_delivery":true`，沿用预览版本、申请天数、原因及审批人等字段。原因只写获批用途或审批编号，勿填目录、日志、凭证或检索词。终审沿用本人已核实渠道一次性交付专用令牌。若不能批准个人渠道接收凭证，使用手工流程。查询链路不触发任何通知。
- 签发不自动开通日志源。另行审核租户、用户、授权、令牌内部 ID、主机、目录、文件、字段、有效期和版本，写入独立的只读策略。策略不存 PAT 值。换发必须重新绑定，扩大权限需重新核准。普通 PAT 只能通过独立审批附加日志授权，原范围保持不变，日志 PAT 不能用于普通业务或管理接口。

## 平台配置示例

```yaml
host_logs:
  policy_file: /etc/example/log-policy.json
```

策略文件按请求读取，回包前再核验。更新采用原子替换。缺少策略、配置损坏、未批准必要审计、授权冲突、版本错误和失效状态均拒绝。`complete` 表示已核对获准集合的完整性，`files` 仅列该令牌获准的文件。两端同名、同别名、同版本，不同令牌可以有不同的授权子集。

```json
{
  "version": 1,
  "audit_approved": true,
  "tls": {"ca":"/etc/example/ca.pem","cert":"/etc/example/controller.pem","key":"/etc/example/controller.key"},
  "rules": [{
    "tenant_id":"tenant-demo","user_id":"user-demo","grant_id":"grant-demo","token_id":"token-demo",
    "host_instance_id":"host-demo","agent_id":"agent-demo","source_id":"orders-app",
    "directory":"/var/log/example/orders","manifest":"m1","revision":"r1",
    "approval":"approval-demo","expires":"2027-01-01T00:00:00Z","complete":true,
    "endpoint":"https://192.0.2.10:9443","peer":"agent.example.invalid",
    "files":[
      {"name":"orders.log","file_id":"current","fields":["time","level","event","message"]},
      {"name":"errors.log","file_id":"errors","fields":["time","level","event"]}
    ]
  }]
}
```

## Agent 配置示例

专用模式只接受 `--log-read-config=/etc/example/log-reader.json`。它跳过旧模式的工作目录、备份、HA、运维端点和探测功能。独立端口只接受带客户端证书的 `POST /v1/host-logs/query`。使用 TLS 1.3，`peer` 与 `controller` 分别对应服务端和客户端证书身份。代理和其他主机不得替代指定 Agent。配置更换后原进程拒绝查询，需在受控变更流程中用新配置重新启动专用进程。

```json
{
  "version":1,"listen":"192.0.2.10:9443","controller":"controller.example.invalid",
  "tls":{"ca":"/etc/example/ca.pem","cert":"/etc/example/agent.pem","key":"/etc/example/agent.key"},
  "health_file":"/run/example/health.json","parallel":1,
  "thresholds":{"max_cpu":90,"min_free_mib":1024,"max_io":90},
  "sources":[{
    "tenant_id":"tenant-demo","host_instance_id":"host-demo","agent_id":"agent-demo",
    "source_id":"orders-app","directory":"/var/log/example/orders","manifest":"m1","revision":"r1",
    "expires":"2027-01-01T00:00:00Z",
    "files":[
      {"name":"orders.log","file_id":"current","fields":["time","level","event","message"],
       "format":"text","timezone":"UTC","owner_uid":101,"index":"orders.idx"},
      {"name":"errors.log","file_id":"errors","fields":["time","level","event"],
       "format":"java","timezone":"Asia/Shanghai","owner_uid":101,
       "inline":{"device":1,"inode":20,"size":0,"modified_ns":1,"segments":[]}}
    ]
  }]
}
```

`health_file` 只读现有获准监控的指标。示例为 `{"at":"2026-12-29T01:14:59Z","cpu_percent":15,"free_mib":4096,"io_percent":10,"healthy":true}`。指标超过 10 秒、缺失、异常或超阈值时限速或停止。读取进程不新增采集或运行探测命令。

### 时间索引

`inline` 和 `index` 二选一。下例为与 `orders.log` 同目录的已登记只读 `orders.idx`。序号、大小和时间均为示例。真实文件必须由已获准的生产方封存并提供可信边界。设备号、inode、文件长度和纳秒修改时间必须精确匹配打开的同一代文件。修改时间仅用于校验文件身份。

```json
{
  "device":1,"inode":19,"size":44,"modified_ns":1,
  "segments":[{"from":"2026-12-29T01:00:00Z","to":"2026-12-29T01:01:00Z","start":0,"end":44}]
}
```

字节和时间均为左闭右开。分段按字节从 0 起连续排列，每段包含完整事件及换行符，事件时间必须落在声明时段内。每个侧索引最多 128 KiB 且不超过单文件预算份额，最多 1024 段。只读完全落入请求时段的段，跨界段不补读。未索引的尾部标记 `unindexed_tail`。快照不匹配时拒读，读取中变化则停止对应文件。持续追加且无法提供稳定快照的活跃文件不适合此模式。

支持 `java`、`nginx`、`mysql`、`postgresql`、`redis`、`json`、`text` 的已识别模板。时间、级别和事件码为必需授权字段。`message` 只输出固定事件说明。`event_id` 仅用于可信 JSON 事件去重，原值不返回。模板以外的文本、堆栈、SQL、URL、令牌与个人信息均不透传。缺少可信时间定位、模板不支持或边界不清时禁止分析相关正文。不得为扩大命中而改查其他目录或时段。

## 查询示例

`POST /api/v1/query/host-logs`，使用 `Content-Type: application/json` 及 `Authorization: Bearer <已获批的原业务 PAT 或独立日志 PAT>`。不传 URL 查询串。

```json
{
  "host_instance_id":"host-demo",
  "source_id":"orders-app",
  "directory":"/var/log/example/orders",
  "level":"ERROR",
  "limit":50
}
```

- 目录必填且精确匹配。省略 `file_names` 分析全部已授权清单文件，指定 `"file_names":["orders.log"]` 只访问该文件及获准的必要索引。文件名以字母或数字起始，只含 ASCII 字母、数字、点、下划线及连字符，最长 96。禁止通配、空列表、重复、路径和混入未授权文件。每批最多 128 个文件，超过时请求被拒绝，需明确选择文件。
- 省略 `from` 和 `to` 时使用受理前 24 小时。显式范围示例为 `"from":"2026-12-29T09:00:00+08:00","to":"2026-12-29T09:15:00+08:00"`，成对提供带时区的 RFC 3339 时间，跨度最多 24 小时，不得晚于受理时间。展示时间以 UTC 为准。
- 支持 `ERROR`、`FATAL`、`WARN`、`INFO`、`DEBUG`、`TRACE`。`keyword` 最多 64 字符，只对获准级别、事件码和模板说明做字面匹配。`limit` 默认为 50，范围 1–200，仅限制返回明细。

示例结果节选。`bytes_read` 含索引和正文，`index_bytes` 仅指索引。示例将索引代码块按 UTF-8 计算，不含末尾换行。实际响应另含请求 ID、主机、日志源、文件模式、逐文件原因、证据和建议。

```json
{
  "time_range":{"mode":"default_24h","from":"2026-12-28T01:15:00Z","to":"2026-12-29T01:15:00Z"},
  "files":[
    {"file_id":"current","bytes_read":192,"index_bytes":148,"coverage_percent":0.07,
     "read_ranges":[{"from":"2026-12-29T01:00:00Z","to":"2026-12-29T01:01:00Z"}],"partial":true,"reasons":["coverage_gap"]},
    {"file_id":"errors","bytes_read":0,"read_ranges":[],"coverage_percent":null,"partial":false,"reasons":[]}
  ],
  "records":[{"file_id":"current","time":"2026-12-29T01:00:00Z","level":"ERROR","event":"upstream_timeout","message":"上游响应超时"}],
  "analysis":{"matching_events":1,"returned_records":1,"coverage":"partial","confidence":"low"},
  "partial":true,"reasons":["coverage_gap"]
}
```

`read_ranges` 表示能证实完整检查的时间区间，`coverage_percent` 按区间并集计算，无法证实时为 `null`。空文件或已证实无该时段记录时不虚构读取时段。读取的分段只覆盖部分请求时间时标记 `coverage_gap`，`analysis.coverage` 反映实际覆盖情况。`partial` 亦含明细截断。统计与返回条数分开，仅在有可靠时长时提供频率。无命中和局部命中均不能证明全天正常。建议不会自动执行。

## 限制和失败处理

每次请求最多 4 KiB，时限 5 秒，全部选中文件与索引合计最多 4 MiB，按文件轮流读取，每块最多 64 KiB，行长最多 8 KiB，多行事件最多 64 行及 64 KiB。回包最多 128 KiB，优先减少明细。每台主机并发默认 1，最多 2。以分钟为窗口，令牌 10 次或 32 MiB，租户内用户 20 次或 48 MiB，目录 48 次或 48 MiB，主机 64 次或 64 MiB。进程重启首分钟字节额度减半。计数仅在内存短时保存，查询不会自动重试。

| HTTP | 含义及处理 |
| --- | --- |
| 400 / 413 | 请求无效或超限。检查目录、文件、字段、时间和体积 |
| 401 / 403 | 凭证无效、权限不足、来源或安全通道不符 |
| 404 | 目标不可用或不可见，不提供资源枚举线索 |
| 429 | 并发或累计额度耗尽 |
| 503 | 配置、主机、证书、审计或读取不可用。`time_boundary_unknown` 表示时间无法定位，`unsupported_format` 表示无法安全解析，`host_busy` 表示负载保护 |
| 504 | 超时或取消，丢弃分析 |

结果只在必要的最小化审计成功后回传，响应禁用缓存。审计复用既有表，记录请求 ID、时间、已确认的用户和资源内部 ID、固定接口、状态和原因码。成功时同步更新本次实际使用的那一枚令牌的最近使用时间。不记录令牌值、目录、物理文件名、检索条件、日志或报告。配置未批准审计时禁止读取。

## 撤销与回退

已有业务 PAT 的附加授权按[单独撤权与回退流程](pat-host-log-binding.md#4-查询撤权与回退)处理，切勿误撤原授权。以下步骤仅用于停用全部独立日志 PAT 且没有共用 PAT 绑定的情况。

停止签发，移除专用策略绑定并按 ID 撤销对应的日志 PAT 和日志授权。确认所有副本生效、在途请求结束后，停用专用进程，清空 `host_logs.policy_file`，再按需回退版本。保留普通授权、机器通道设置及已有审计保留策略。不可在仍有有效日志凭据时回退至不识别该范围的旧服务端。
