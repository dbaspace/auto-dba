# 功能说明

<p>
  <img src="assets/keeplus-lockup.svg" alt="KeePlus" width="220" />
</p>

**KeePlus**（工程仓库 / 进程名 `auto-dba`）是面向 DBA 与开发的运维自助工作台。业务对象（实例、库、账号、审批人）登记在平台内，工单、查询、同步、迁移、闪回、归档、集群部署与告警都围绕这些登记对象执行。页面权限按菜单树授予，写操作另有独立的操作权限；业务数据按**多租户**行级隔离。

侧栏按下面的目录组织。目录本身不可进入，子项才是页面。按模块写的产品需求见 [prd/README.md](prd/README.md)。模块关系总览见 [architecture.html](architecture.html)。集群部署（StarRocks 等工作台）方案见 [sr-cluster.md](sr-cluster.md)。**K8s 多集群纳管与数据库上 K8s** 产品与分期方案见 [k8s.md](k8s.md)。

**部署与配置**：元数据为 PostgreSQL。本地可只用 `config/config.yaml`；生产推荐敏感项进 **Nacos**（本地仅引导），见 [nacos-config.md](nacos-config.md)。**打包部署**（一体 / 仅后端 / 仅前端 / Docker）见 [deploy.md](deploy.md)（勿在 CentOS 7 上装 Node 构建）。**多租户**模型、划拨、跨租授权与 ACL 见 [tenancy.md](tenancy.md)。日常怎么用见 [ops-manual.md](ops-manual.md)。

## 角色

| 角色 | 说明 |
|------|------|
| 管理员 | 全部功能，含用户、角色、菜单等权限治理 |
| 运维 | 业务配置与运维操作，不含用户 / 角色 / 菜单治理 |
| 开发者 | 与运维的业务权限相当，不含权限治理。LDAP / SSO 首次登录自动创建的本地用户默认此角色 |
| 只读 | 仅可查看已授权页面，不能新建、编辑或删除 |

本地种子账号为 `admin` / `admin`，首次登录后应修改密码。

## 登录与账号

- **本地登录**：用户名密码，带验证码。连续失败会锁定账号。
- **LDAP**：按目录校验登录名，把邮箱写入用户管理，显示名取中文名（与登录名相同的属性会跳过）。紧贴在汉字前的工号前缀会去掉，例如 `a934g8f8韩晓锐` 显示为 `韩晓锐`。
- **登录页记忆**：按认证方式（平台 / LDAP / SSO）分别维护多账号历史（`login_accounts_{mode}`），用户名可下拉选择；可选「记住密码」按账号存清本地。LDAP 不再预填平台 `admin`。
- **SSO**：支持授权码与密码模式，登录后换取本系统 Token。详见下文「SSO」。
- **选租户**：用户可属多个租户；登录后若有多个有效成员则进入 `/select-tenant`，JWT 写入当前 `tid`。顶栏可切换租户（业务租户成员）。
- **迁租会话自愈**：加入业务租户并离开 default 后，若旧 JWT 仍停在失效租户，刷新页面时 `/auth/me` 会自动换票到剩余唯一租户（或多租户时要求重选），避免空菜单与业务 API 403。
- **LDAP / SSO 首次登录**：自动创建本地用户（默认角色 developer），且仅在尚无任何有效租户成员时加入**默认租户**；之后由管理员加入业务租户（普通用户加入非 default 后会离开 default；平台管理员可同时保留默认租户）。详见 [tenancy.md](tenancy.md#成员归属)。
- **忘记密码**：通过已配置的邮件发送重置链接。
- **空闲退出**：登录后按全局空闲时长自动登出；时长为 0 时关闭。登出不清 `auto-dba-app-tabs:{userId}`，再次登录会恢复上次打开的 Tab。
- **水印**：可按用户开启页面水印。

认证、邮件和通知开关都在「用户权限 → 认证配置」。通知 Tab 可分别开关：工单创建（审批人）、执行失败（提交人）、审批后待执行（提交人）、待执行超时告警（提交人，默认 2 小时、同一工单只发一次）、备份失败；以及告警外发（Webhook / 企微应用 / 电话网关 / 邮件，各有独立「用于告警」开关）。另支持飞书私聊、飞书告警应用、短信、钉钉/飞书群机器人等事件开关；这些渠道的 **app_id/secret 等凭证只配在 Nacos `notify` 段**（见 [nacos-config.md](nacos-config.md)），UI 仅显示是否就绪。群机器人 URL 在 Nacos，**告警/工单方向在通知页按条配置**（可开「工单待审打群」）。监控告警外发支持全局频控（默认 15 分钟最多 3 次触发/续报；**恢复通知必发一条**，见 [alerts.md](alerts.md)）。邮件类需 SMTP 就绪且对应用户已绑定邮箱；飞书私聊需用户在「用户管理 → 同步 Lark」同步过飞书身份（只同步登录过的用户；企业邮箱在飞书查不到时可在编辑用户里填「飞书邮箱」），或手工填 `im_type=lark` + `im_account`（user_id）。告警渠道与路由说明见 [alerts.md](alerts.md)。

### SSO

配置页：用户权限 → 认证配置 → **SSO**。开关与 Client Secret 等保存在元库全局参数 `sso_config`（Client Secret 用当前 `app.jwt_secret` 加密）。启用并保存后，登录页「认证方式」出现 SSO。

| 授权模式 | 登录方式 | 说明 |
|----------|----------|------|
| 授权码（默认） | 登录页选 SSO 后跳转 IdP | 须填写与 IdP 白名单**逐字相同**的回调地址；跳转 Authorize **不依赖** Client Secret，换票才需要 |
| 密码 | 登录页选 SSO 后填账号密码 | 需 IdP 支持 password grant |

**回调地址（授权码）**

- 前端回调示例：`http://127.0.0.1:5174/auth/callback`（本地 Vite）或生产前端 Origin + `/auth/callback`。
- 也可登记后端回调：`http://<api-host>/api/v1/auth/sso/callback`。
- IdP 通常不把 `localhost` 与 `127.0.0.1` 视为同一地址，本地开发请与打开页面的 Host 保持一致。

**与 `jwt_secret` 的关系**

Client Secret（及 LDAP Bind 密码）用字段加密密钥落库（优先 `app.crypto_secret`，未配置时回退 `jwt_secret`；密文为 `enc:v2`）。通过 Nacos **更换 `crypto_secret` 且未保留 `crypto_secret_previous`**（或旧部署只换了 `jwt_secret` 且曾用其加密）后，旧密文无法解密：登录页仍可能显示 SSO（`enabled` 仍为 true），但换票会提示需重新保存 Secret。处理：到认证配置 → SSO **重新填写 Client Secret 并保存**（LDAP 同理重存 Bind 密码）；或轮换时先填 `crypto_secret_previous`。详见 [Nacos 配置](nacos-config.md)。

**排障**

| 现象 | 常见原因 |
|------|----------|
| 登录页没有 SSO | 未启用、未点保存，或前端代理与后端连的不是同一元库 |
| 跳转 Authorize 失败 / 提示未启用 | 库中 `enabled` 仍为 false（改开关后未保存） |
| 能跳 IdP，换票提示 Secret 解密失败或需重新保存 | `jwt_secret` 已变更，或从未正确保存过 Client Secret |
| 回调报 redirect_uri 不一致 | 回调地址与 IdP 白名单、当前页面 Origin（含 localhost vs 127.0.0.1）不一致 |

## 仪表盘

路径 `/ops/dashboard`。汇总工单数量与状态、按类型和机房分布，并提供工单草稿入口与近期查询审计摘要。可从这里跳到各类工单申请页。

## 数据查询

在已登记实例上做只读探查，语句写入查询审计。

| 页面 | 路径 | 说明 |
|------|------|------|
| 数据库 | `/ops/query` | 选择环境与库执行 SQL，支持收藏语句、取消执行、同名库切换环境。有选中时只执行选中；`--`、`#` 和块注释里的分号不另算一条，只剩注释不能执行。`#>` 仍是 PostgreSQL 运算符 |
| Kafka | `/ops/kafka-query` | 侧栏按本租户可见 **Kafka 域名**（`GET /access-domains?db_type=kafka`，无域名时回退实例）；查看 Topic 元数据并抽样消息 |
| Redis | `/ops/redis-query` | 侧栏按 **环境 → 域名 → 逻辑库** 选择连接（优先域名表）；每个域名单独开页签，页签从页面左侧起排，名称只显示域名前 10 个字符；命令与结果互不覆盖；执行允许的只读命令 |

## 工单

申请类工单提交后进入审批；审批人来自已登记库（分库时按库名/族前缀匹配库级审核人，否则回退实例审批人）。DDL、DML、DQL 和闪回可以另绑审核人模版：第一级仍是库审核人，模版只追加后面的自定义级别。模版可绑在租户、实例或已登记库上，库优先于实例、实例优先于租户；同一类工单所选目标的模版不一致时不能提交。没绑模版时仍只走原来的一级审核人。云资产申请是单独类型，只绑在租户上，创建云资源时按模版级别审批，不补库审批。未登记的库不能提交；有配置时**所选审核人**须在库/实例审批人名单中，提交人无需在名单中。工单列表可按状态跟踪，详情页查看审批与执行结果。提交者可在待审批时[更换审核人](ticket-assignee-transfer.md)；超级审核白名单见全局参数 `issue_global_approver_whitelist`。

**数据源按实例域名选择**：DDL / DML / 建库 / 权限申请的「数据源」选项来自 `GET /access-domains`（本租归属 ∪ `domain` grant；一域名一条，标签为域名）。DDL、DML、DQL、建库和权限申请的数据源关键字只匹配下拉里展示的域名，实例名不参与。选库时关键字只匹配库名。选定域名后加载该实例已登记库；库未绑定 `domains` 时仍可选（与后端一致），有绑定则只保留命中所选域名的库。跨租授了域名/实例（或本租划拨了域名）时，列表会展开该实例上可见归属的已登记库（含库仍在异租、域名/实例已在本租的情况），无需再单独授库；同实例多域名滤空时回退展示。提交写入工单 `domain`，执行时以该域名作为连接 Host。

申请页环境收成「生产 / 测试」（未归组的编码为「其他」），并据此过滤数据源。分组来自 Nacos/本地 YAML 的 `ticket.env_groups`；省略时编码含 `test`/`dev` 或等于 `uat` 归测试，其余归生产。不改实例登记上的具体环境编码。见 [nacos-config.md](nacos-config.md)。Git 仓库的 Harness 用只读接口问生产 DDL 是否已经执行，由流水线决定是否拦住发布，见 [gate-release.md](gate-release.md)。页面上的 DDL 版本管理不拦截发布。

| 页面 | 路径 | 说明 |
|------|------|------|
| 工单列表 | `/ops/tickets` | 全部工单的查询、审批与执行记录；展示申请原因、环境、数据库类型；DQL 导出文件就绪后状态为「已下载」。DDL 执行中显示进度（含远程执行器当前库与语句）；可筛选「已终止」。服务重启后会回收仍标执行中、但进程已不在的工单。页内可进「DDL 版本管理」（`/ops/ddl-release`）：按逻辑 SHA 对照测试与生产，展示服务名，不拦截发布。见 [ticket-version.md](ticket-version.md) |
| DDL 工单 | `/ops/ddl` | 结构变更。提交前按审核规则做 SQL 检查（结果可按状态过滤、按屏分页），支持美化与关键字高亮；可看执行影响；可多选域名级数据源（下拉内关键字过滤、全选/反选匹配项）。库或实例的归属租户打开「提交 DDL 须选择服务」时，服务下拉与数据源相同，可过滤、全选和反选；同一逻辑 SHA 必须是同一组服务。开关看归属租户，不看提交人当前租户。DML 和其它工单不选服务。规则见 [PRD 工单](prd/03-tickets.md)。勾选分库并填写前缀时，PostgreSQL 按前缀现查数字后缀库并逐库执行；选了多个实例时，只要求代表实例登记代表库，其它实例只要求实例可见，不要求登记同名库。未分库或前缀为空时，每个实例仍要求登记同名库。其余分库不要求逐个登记；某个库失败后继续其余库，汇总写明成功与失败个数；重试按库跳过已成功的库。执行中显示进度。多个实例同时执行，同一实例上的库仍按顺序。选了多个实例时，终止前要勾选实例，只停选中的实例，其它实例继续；未完成的实例都停掉后工单才变为「已终止」。单个实例仍一次终止整单。审核人、admin 或 DBA 租户成员可终止。StarRocks 的 ALTER、DROP、TRUNCATE 和 CREATE ROUTINE LOAD 在提交前按每个选中实例确认目标表存在，缺表不能提交；CREATE TABLE 不要求表已存在。PostgreSQL 的 ALTER、DROP、TRUNCATE 同样按每个选中实例确认目标表，`public.tbl` 里的 public 是 schema，不拿来和所选库名比较。PAUSE、RESUME、STOP ROUTINE LOAD 可作为 DDL 提交，不查表。勾选分库或分表时仍跳过这次连库核对。全局参数 `ticket_ddl_constraint_check_enabled` 默认开启，关闭后跳过全部 SQL 审核、只保留提交门禁，详情会标明。PostgreSQL `ADD COLUMN IF NOT EXISTS` 在列注释规则开启时仍要带 `COMMENT ON COLUMN`。StarRocks 加列时，ARRAY、MAP、STRUCT、JSON、BITMAP、HLL、PERCENTILE 不要求 DEFAULT 和 NOT NULL；同一条语句里的普通列仍要求 |
| DML 工单 | `/ops/dml` | 数据变更，同样走审核与审批；填写 SQL 支持美化/高亮，检测结果分页与状态过滤。可以同时多选数据源和库。同一实例的多个地址都保留。数据源关键字只匹配域名。选了多个地址时，名单是各地址上明确绑定该域名的库的并集；每个地址都有的库只显示库名，只在部分地址上的库带上那些域名。没绑定域名的库不进入多地址名单。只选一个地址时，没绑定域名的库仍可选。提交后每个地址只执行自己登记且被选中的库。库已登记但当前租户未获授权时，检测和提交写明登记租户。多个地址或多个库时，提交只做一次静态规则，不再逐库连线和 EXPLAIN；只选一个地址和一个库时仍逐条确认目标表。某个库在所选地址上都没有登记，或某个地址一个选中库都轮不到，不能提交。同一实例上的地址和库按顺序执行，某个库失败后该实例后面的目标不再执行。不同实例仍然同时执行。重试跳过已经全部成功的库。关键字过滤后的全选、取消和反选只作用于当前匹配项。`WITH ... UPDATE` 的 CTE 结束括号单独成行时仍是一条语句，EXPLAIN 带上后面的 UPDATE。只有 CTE、后面没有 SELECT、INSERT、UPDATE、DELETE 的片段不送去 EXPLAIN。PostgreSQL 和 StarRocks 的每一条语句都做静态规则和 EXPLAIN。缺表写在该语句同一行上；静态错误和缺表同时存在时也仍是这一行。某一条静态失败不挡住其余语句。超过 20 行且有错误时默认只显示错误。缺表不能提交。PostgreSQL DML 由平台包事务执行，脚本中的 `BEGIN`/`COMMIT`/`ROLLBACK` 会被忽略（避免与外层事务双重提交）；会话号在事务连接上读取，避免占死连接导致「执行中」却不落库 |
| DQL 工单 | `/ops/dql` | 数据导出。左侧填环境、库、审批人和事由，右侧写查询 SQL。超过 500 行，或敏感列要明文导出时，需要 DBA 和安全两关。绑了审核人模版时，缺的这两关排在库审批之后、模版自定义级别之前；模版里已经有的 DBA 或安全级别留在原位。审批人从「敏感数据脱敏 → 导出审批人」选取。这两关可以由对应名单里的人、平台管理员或全局审核白名单审批；关掉「启用脱敏」不会取消超过 500 行的这两关。待办和工单列表不限当前租户。审批通过后发起人确认格式即异步导出：按环境就近本机或 SQL 执行器查询编码并 gzip 落盘（`*.csv|json|sql.gz`），再下载（浏览器原生下载，刷新不中断）。详情里执行 SQL 下方可预览 1 行：末尾改为 `limit 1` 并去掉 OFFSET，只读，语句超时约 8 秒；列多时只在预览表里左右滚动。预览不改工单、不覆盖导出文件，敏感列按该工单的导出要求打码。详情单列展示下载流程（含执行方式/执行器地址与进度）；缺执行器时拒绝硬跨网直连；失败可重导无需重审；临时文件约保留 7 天。远程导出须同步升级 sql-agent |
| Kafka 工单 | `/ops/kafka` | 创建或调整 Topic；地址选自域名管理（本租户可见），环境选自环境管理 |
| Redis 工单 | `/ops/redis` | 按 Redis 命令规则提交变更；地址选自域名管理，环境选自环境管理 |
| 权限申请 | `/ops/dcl` | 为数据库账号申请权限并选择目标库。PostgreSQL：提交/执行时按库查 `pg_database.datdba` 写入可执行 `ALTER DEFAULT PRIVILEGES FOR ROLE`；schema 仅 `GRANT USAGE`（无 CREATE）；账号不存在则 `CREATE USER … ENCRYPTED PASSWORD` 并飞书通知密码；逐库 CONNECT + 表/序列授权（勾选 SELECT/INSERT/UPDATE/DELETE）。MySQL/StarRocks 为库级 GRANT。与平台资源申请不同 |
| 平台资源申请 | `/ops/resource-apply` | 资源可见：申请库/域名/主机/集群对本租户可用（同租 ACL、跨租 grant、默认租户划拨）。库审核人：从本租成员多选用户写入所选库 `approvers`（私有库同步开通可见）。划拨/跨租可见性工单审批人 = 平台管理员 ∪ `issue_global_approver_whitelist` ∪ **dba 租户成员**；平台管理员/白名单可跨租查看全平台该类工单，dba 等普通审批人可看 `assigned_to` 为自己的异租单。均审批后自动生效；不替代手工划拨与 DCL |
| 云资源申请 | `/ops/cloud-apply` | 申请主机、PostgreSQL、Redis、MySQL 或 Kafka。创建仍生成原来的云变更工单。当前租户绑了「云资产申请」模版时按模版级别逐级审批，不补库审批；没绑时审批人不变。变配和重启仍在云资源列表发起，不读这份模版。云主机创建尚未开放 |
| 新增数据库 | `/ops/createdb` | 在已登记实例上申请建库；成功后开通账号。本次新建的已登记库把申请者设为默认审核人，归属设为该工单的租户；库已经登记过时不改。邮件、飞书通知和账号登记不变。PG 库内授权与权限申请相同（查 datdba → `FOR ROLE`；schema 仅 USAGE，无 CREATE） |

申请页支持草稿。DDL / DML 在执行前可生成影响说明。详情「执行 SQL」默认折叠并支持复制；执行明细中失败语句保留全文。DDL / DML / 建库在审批通过或手动执行后先置「执行中」并立即返回，后台脱离 HTTP 超时执行；详情页轮询至成功或失败。大批量结果自动收敛（按库汇总计数、失败全留、成功抽样、清空冗长 success_sqls），防止结果 JSON 撑爆内存或落库失败。不抬高全局 HTTP WriteTimeout。执行失败、审批后仍待执行、以及长时间停在待执行，可按通知配置邮件告知提交人。多语句缺分号可由审核规则 `SQLRequireSemicolon` 拦截（默认开启）。

## 同步与迁移

| 页面 | 路径 | 说明 |
|------|------|------|
| 同步列表 | `/ops/slots` | 采集并查看 PostgreSQL 逻辑复制槽（pid、flush LSN、按 restart_lsn 计算的滞后字节）。初始化任务优先匹配槽；批量重启跳过把 `*-add` 任务名当成 Connector。可按状态、积压、域名、任务名筛选；可刷新当前列表（不触发采集）；支持手动采集（显示进度）。平台定时任务 `sync.slots.collect` 按全局参数 `slot_monitor_collect_interval_sec`（默认 60 秒）周期采集。建 CDC 任务只登记槽名，不覆盖已采集的 LSN。采集按全局唯一的 `slot_name` 覆盖同一行的 pid、LSN、滞后（主机写法不同也不另插一行），并保留 id。**批量重启**（对齐 Hub）：提交 `items[{host,port,slot_name}]`（稳定键，兼容旧 `ids`）；确认后异步执行——先对业务库 `UPDATE tbl_heartbeat_table`，再 `POST .../connectors/{name}/tasks/0/restart`（不走 CDC 任务页的 includeTasks 全量重启）；页面显示重启进度。采集与重启互斥；操作日志写入 `tbl_sync_slot_op_logs` 持久化，同页「查看操作日志」可查看。不删除 PostgreSQL 复制槽 |
| CDC 同步任务 | `/ops/cdc` | 创建、启动、停止同步任务，查看链路、表映射、加表与运行日志。列表 description 瘦身（`list_table_counts`）；运行中初始化任务按当前页探测链路；后台周期扫表结构差异。详情页签懒加载。列表勾选初始化任务后可批量新增、修改或删除 Debezium 配置；连接身份和库表范围的 key 不能改。已是目标值的任务跳过。预览的将提交列表带上任务名和当前配置值。需要审核时每个任务生成一条配置变更，通过后只改这些 key 并重启 Connector，不重建槽和 publication；任务已暂停时只保存，恢复或手动重启后生效。Debezium 配置页查看时为「编辑」，进入编辑后提交为「保存」，切走页签保留未保存内容。加表预览在父 Connector 上追加表清单，Routine Load 名为 `rl_` 加目标表名。初始化缺 `debezium_signal` 时提交后自动创建。StarRocks 建表按 PostgreSQL 列类型映射。初始化任务可修复源端地址。Connector 缺失时可[重新初始化](cdc-reinit.md)。服务重启后，超过 5 分钟仍在编排中的任务标为失败并可重试。**新增同步表 / 源表加列**支持跨多实例一次勾选多分库 init（上限 128，可全选当前筛选）；`init-list` 支持 `env`/`q`；批量预检逐父返回 checks；确认页展示批量提交计划。已同步口径含 pending/error 子任务占用；`sync_approval_enabled=false` 时免审直跑；分表扩展复用已有目标跳过 SR/RL；batch 接口 404 时前端逐父降级创建。加表写父 Connector 时分表组用 regex `table.include.list`，并写入 `ByLogicalTableRouter`（transforms 链含逻辑名 + 四字段），与创建 init 一致。批量加表时子任务链路名按各自父任务改写/编排；Debezium 按分库过滤后再合并 include 与路由，并记配置版本。列表与详情只展示源端生效地址（任务 `source_host` > Debezium hostname > 实例 host）。修复源端只追加实例域名、不改实例 host/port；「一并修复」默认关闭，且仅覆盖同实例、修复前地址相同的运行中初始化任务。源库连接与重新初始化优先用任务 `source_host`。平台管理员在租户审计模式下可将初始化任务连同子任务划拨到指定租户；划拨不改实例归属，任务归属租户的详情、可选表、Publication、结构对比、加表提交按任务使用其源/目标实例（实例列表不变）。加表可选表按每个父任务分别计算，并核对源库 publication：记录已加但 publication 缺失的表可重新加；跨多个源实例混选时提示。多父下一步去掉重复 synced-tables 等待并瘦身响应；异地按 idc 走 sql-agent `POST /v1/sql/meta` 就近拉表（须升级执行器；无执行器不硬跨网） |
| 数据迁移 | `/ops/migration` | 库表或整库迁移，支持对象选择、预检、执行与校验。新建任务分别选择源端环境、目标端环境，地址列表按各自环境过滤；只传原来的单一环境时两端都用该环境。新建时预检所选目标库是否存在，不存在则不创建任务并留在创建页；缺库不再拿默认库做同名表和结构比对。重新编辑已有任务时，预检失败仍保留任务。PostgreSQL 会迁移扩展、序列、索引，外键和触发器在数据完成后创建；`GENERATED ALWAYS` 不走 COPY。详情页签显示任务名 |
| 表结构对比 | `/ops/migration/compare` | 同族实例异步对比结构，生成只增不删的修复 SQL |

**CDC** 的链路是 PostgreSQL 逻辑复制 → Debezium / Kafka Connect → Kafka → StarRocks。一个任务内维护源表与目标表的绑定；提交前只对代表库做表存在性预检。外部地址未配置时任务可以先落库，执行时返回「未配置」，不会中断进程。

分表不拆任务：同一条初始化任务用 `table.include.list` 正则和 `ByLogicalTableRouter`，Kafka topic 用逻辑表名一份。分库在全局参数 `sync_shard_fanout_on_approve=true`（默认）时，审批通过或免审创建后拆成每个有表的物理库一条单库 init；汇总任务状态为 `superseded`，默认列表不展示（按该状态筛选仍可看到）。各库 publication、slot、connector 各自一套，topic 与 Routine Load 共用汇总任务的 `topic_prefix`。开关为 false 时不拆任务，仍在这一条任务里按库串行建 publication、slot 和 connector。

Publication 与 Debezium connector 同名。未改名时为 `rt_{环境}_{库名}`；提交前可以改 publication（写成 `srt_…` 即用该前缀），connector 与之相同。Slot 为 `slot_{环境}_{库名}_{6位}`，不跟随自定义 publication。分库时用户改的 publication 只用于代表库，其它库按各自库名生成。初始化会 `CREATE PUBLICATION` 并创建复制槽；publication 已存在且不是整库发布时再 `ALTER PUBLICATION ADD TABLE`，并对本次纳入的表设置 `REPLICA IDENTITY FULL`。整库发布（`FOR ALL TABLES`）直接失败。加表不新建 publication 和 slot，只 `ALTER PUBLICATION ADD TABLE`。

**数据迁移** 可在「迁移设置」里配置审批与全局性能参数；对象存储在「配置中心 → 对象存储」维护，创建任务选择 OSS 中转时直接引用。

**表结构对比** 只支持同族互比：PostgreSQL 族之间，或 MySQL / TiDB / OceanBase 之间。修复 SQL 方向是源端到目标端，不生成删除语句。详见 [表结构对比](migration-schema-compare.md)。

## 数据安全

### 数据备份

面向已登记 **PostgreSQL / MySQL** 实例的逻辑全量备份：策略、手动/定时执行、本地或 S3 存储、运行观测；生产推荐 Backup Agent。与闪回、归档「备份到目标」互补。设计见 [数据库备份管理系统](backup.md)。

| 页面 | 路径 | 说明 |
|------|------|------|
| 备份策略 | `/ops/backup/policies` | CRUD、逻辑/物理方式、启用/停用、立即执行 |
| 执行记录 | `/ops/backup/runs` | 状态、大小、校验与日志（含物理链 parent） |
| 备份存储 | `/ops/backup/settings` | 本地/S3 存储池 |
| 平台 Agent | `/config/agents` | 配置中心登记 / SSH 下发；归属 backup/rdb/ha，业务按归属引用 |

物理备份（`physical_full` / `physical_incr`）强制 Agent：`pg_basebackup` / `xtrabackup`。**恢复工单**已落地（`/ops/backup/restore` → `backup_restore`）：逻辑 / 物理全量 / PITR（本机 WAL·binlog 目录 + 时间点）。详见 [roadmap-gap-fill.md](roadmap-gap-fill.md)、[backup.md](backup.md)。

### 数据闪回

面向 PostgreSQL，用 WAL 与堆页死行把误删或误改的数据找回来。默认不修改 `REPLICA IDENTITY`；普通表在 VACUUM 前靠全页写和堆页补齐非主键列。

| 页面 | 路径 | 说明 |
|------|------|------|
| 仪表盘 | `/ops/flashback/dashboard` | 闪回概览与快捷入口 |
| 闪回任务 | `/ops/flashback/tasks` | 按库表和时间范围发起闪回。工单执行中终止时，对应闪回任务一并停止 |
| 历史记录 | `/ops/flashback/history` | 已执行闪回的结果与明细 |
| 多云密钥 | `/ops/flashback/cloud` | 闪回使用的云厂商访问密钥 |

### 归档管理

把在线表中的历史数据按策略迁出，并保留执行与告警记录。

| 页面 | 路径 | 说明 |
|------|------|------|
| 控制台 | `/ops/archive/dashboard` | 任务与执行概况 |
| 任务管理 | `/ops/archive/tasks` | 启停、编辑已有任务 |
| 执行记录 | `/ops/archive/runs` | 每次运行的结果 |
| 监控告警 | `/ops/archive/monitor` | 运行异常与告警 |
| 系统设置 | `/ops/archive/settings` | 归档参数与通知 |
| 敏感数据脱敏 | `/ops/archive/masking` | 归档结果中的脱敏规则。「启用脱敏」只控制查询结果打码。「导出审批人」维护数据导出的 DBA 审批人和安全审批人，两份名单分开保存，作为这两关的候选人 |
| 归档报表 | `/ops/archive/report` | 归档量与执行统计 |

## 诊断

| 页面 | 路径 | 说明 |
|------|------|------|
| SQL 洞察 | `/ops/sql-insight` | 六 Tab：SQL洞察 / 洞察分析 / 可视汇总 / AWR报告 / 表空间分析 / 智能分析；壳上统一「设置」入口（`/config/sql-insight`）。写操作权限：活动快照采集 / AWR 生成 / 表空间采集 / 智能分析；可同步云慢日志（见 rbac-permissions） |
| 会话管理 | `/ops/sessions` | 查看会话与锁，可定时刷新，并结束异常会话（PostgreSQL / MySQL 族） |
| 实例总览 | `/ops/instance-overview` | 已登记实例的横向一览，含角色与异常标记。打开只读元库；点刷新才限流采集，并显示采样进度与完成时间。采集 PostgreSQL / Redis 的版本、角色、连接、内存、从库延迟；PostgreSQL 可带云监控存储使用率（已用存储为各库文件合计）；Redis CPU 为近 5 分钟 Prometheus 曲线（redis_exporter）。表内点采样为主，Redis CPU 列为迷你时序 |
| MySQL 慢 SQL | `/ops/mysql-slow` | performance_schema digest Top SQL（只读） |

## 告警管理

平台自建 Ruler，查询全局 Prometheus，管理规则 / 活跃与历史告警 / 静默；支持多档阈值、频控续报、Webhook·企微·电话·邮件外发、抑制、通知路由与值班排班。设计与 API 见 [告警管理](alerts.md)。AIOps 见 [AIOps](aiops.md)。

| 页面 | 路径 | 说明 |
|------|------|------|
| 活跃告警 | `/ops/alerts` | 认领、转派、处理中、恢复、误报、静默、转待办；详情含诊断摘要 / Runbook / 助手 |
| 实时动态 | `/ops/alerts/activity` | 告警触发与恢复、工单、高可用、配置变更、DNS、AWR 按时间归并 |
| AIOps 知识库 | `/ops/aiops/knowledge` | 内置与库内案例（PostgreSQL/MySQL/Redis/StarRocks）、alertname 试算、DBA Copilot |
| AIOps 关联 | `/ops/aiops/incidents` | 按实例时间窗聚合活跃告警 |
| AI助手 | `/ops/ai-assistant` | 整页 DBA Copilot，与知识库内「DBA 助手」共享会话。对上实例后可写一条只读 SQL 并指定库名；登记域名与连接主机视为同一实例。拒绝脚本和写操作 |
| 历史告警 | `/ops/alerts/history` | 已恢复列表与复盘 Markdown |
| 规则管理 | `/ops/alerts/rules` | PromQL 模板、作用域、多档、频控、试跑 |
| 静默管理 | `/ops/alerts/silences` | 按 labels 静默 |
| 通知路由 | `/ops/alerts/routes` | 按 matchers 选渠道与分组 |
| 抑制规则 | `/ops/alerts/inhibitions` | 源告警压制目标外发 |
| 值班排班 | `/ops/alerts/oncall` | 按星期与时段指定接收人 |

依赖：`awr_prometheus_base_url`（SQL 洞察设置）；外发在认证配置 → 通知 Tab。

## 容器管理（K8s）

多集群纳管与数据库上 K8s。方案与分期见 [k8s.md](k8s.md)。

| 页面 | 路径 | 说明 |
|------|------|------|
| 集群管理 | `/k8s/clusters` | 纳管、探测、命名空间划拨 |
| 集群概览 | `/k8s/overview` | 节点/Pod 水位与异常 |
| 节点 | `/k8s/nodes` | 节点列表；cordon/drain |
| 工作负载 | `/k8s/workloads` | Deploy/STS/Pod 等；日志、扩缩、重启、Deployment 回滚 |
| 网络 / 存储 | `/k8s/network` `/k8s/storage` | Service、PVC 等 |
| 资源浏览器 | `/k8s/resources` | CRD 浏览、YAML apply |
| Operator 中心 | `/k8s/operators` | 检测已装，或由平台安装 |
| 数据库服务 | `/k8s/db-clusters` | 模板化创建与运维，自动登记实例 |
| Helm 应用 | `/k8s/apps` | 只读列举 Helm release；install/upgrade 待 SDK |

## 平台运维

| 页面 | 路径 | 说明 |
|------|------|------|
| 多语模版 | `/ops/multilang` | 多语言模版任务的创建与列表 |
| 海豚管理 | `/ops/dolphin` | 按环境代登 DolphinScheduler，同源 iframe 嵌入控制台 |
| Nacos 管理 | `/ops/nacos` | 按环境代登 Nacos 控制台（配置中心「Nacos 配置」录入地址与账号），同源 iframe 嵌入；默认打开配置管理。已有库启动时会幂等补齐表与菜单 |
| SR 控制台 | `/ops/sr` | **仅**检查 StarRocks FE 管理端是否可达并打开控制台 |
| 集群部署 | `/ops/cluster-deploy` | Hub 由 EngineRegistry 驱动：DB/OLAP 自建装机与登记；**接入层代理** HAProxy/Nginx/LVS（发行版包 + **Keepalived VIP**，VIP 占用校验）。StarRocks 的 FE/BE 软件根和 BE 数据目录未在集群或节点填写时，用全局参数 `sr_fe_software_base`、`sr_be_software_base`、`sr_be_data_root`；BE 软件根不回退到 FE。详见 [db-cluster.md](db-cluster.md)、[proxy.md](proxy.md)、[sr-cluster.md](sr-cluster.md)。 |
| 主机终端 | `/ops/terminal` | 对类型为主机的实例打开 Web SSH。会话首次连不上时提示重开且不重连刷屏。密钥布局、登记与排障见 [主机终端](terminal.md)。 |
| 高可用服务维护 | `/ops/ha` | MySQL/PG/Redis HA：观测、维护、计划/强制切换；MHA/Orchestrator/ProxySQL；PostgreSQL·pg_autofailover / Patroni / repmgr（代装、Keeper 启停、VIP 钩子）。详见 [高可用服务维护](ha.md)。 |

海豚与 SR 控制台未配置外部地址时，页面只提示未配置，不提供入口。高可用未配置匹配控制器时不自动 failover。**集群部署**负责新建/登记后的扩缩/升级编排，**不是**高可用切换；各引擎工作台布局不同，见 `docs/sr-cluster.md` / `docs/db-cluster.md` / `docs/redis-cluster.md`。

## 云资源

| 页面 | 路径 | 说明 |
|------|------|------|
| 云 PostgreSQL / MySQL / Redis / 主机 | `/ops/cloud/...` | 按云账号同步资源、看健康，并对已有资源报价、变配或重启。新建资源从工单「云资源申请」进入 |
| 自愈策略 | `/ops/cloud/policies` | 云资源自愈策略 |
| 云账号 | `/config/cloud-accounts` | 登记云厂商密钥；旧路径 `/ops/cloud/accounts` 跳转到此 |

## 多租户

共享部署 + 元库行级 `tenant_id`。默认严格隔离；跨租仅通过**成员加入**、**资源授权（grant，只读）**或平台管理员**审计 impersonate**。设计、API 与防串租清单见 [tenancy.md](tenancy.md)。

| 能力 | 说明 |
|------|------|
| 租户管理 | `/config/tenants`：创建/编辑/删除租户（删除须无成员且无绑定资源）、成员与角色、跨租授权（支持批量授权/撤销）、审计日志；平台管理员可「进入租户模式」与退出。新建可选首位租户管理员，不选则创建者担任，选了其他人时创建者仍是管理员；编辑可改当前管理员；列表展示当前管理员。新建和编辑有「提交 DDL 须选择服务」，默认关闭，只影响之后的 DDL，不改已有工单。顶栏显示租户名称；平台管理员可同时保留默认租户成员 |
| 业务权限 | 侧栏与业务 URN 按**当前租户成员** `role_ids`；平台 URN（用户/菜单/LDAP 等）走全局角色 |
| 可见范围 | 实例/库「全局」= 本租成员可见；「私有」= 仅可访问用户或绑定角色命中（候选项与写入均须本租成员）。异租用户不能靠填 ACL 跨租访问 |
| 划拨 | 审计会话下可将实例/已登记库/**域名**/部署集群/代理划到指定租户；**库与域名可单独归属**（不迁实例），均支持批量指定租户。划拨库到目标租户时会去掉非该租户活跃成员的审核人与可访问用户 |
| 跨租授权 | 资源方租户选出实例/库/域名/集群，授权给**目标租户或指定用户**只读（互斥）；弹窗按类型拉 `grant-resources`，支持多选批量授权与勾选批量撤销（资源下拉可关键字过滤）；用户所属租户已有授权则跳过用户级重复。授权控制可见/使用，不授予工单审批权。划拨时相关 grant 自动迁到新归属（见 [tenancy.md](tenancy.md)） |

删除用户时会清理其租户成员与按用户授权，避免幽灵成员行。

## 用户权限

菜单即权限目录。角色勾选页面后才能进入；页面上的新建、编辑、删除等按钮对应单独的操作权限，后端接口按同一 URN 校验。登记方式见 [权限登记指南](rbac-permissions.md)。

| 页面 | 路径 | 说明 |
|------|------|------|
| 租户管理 | `/config/tenants` | 租户 CRUD（空租户可删）、成员、跨租批量授权/撤销、进入/退出租户模式。新建可选首位管理员，编辑可改管理员，列表展示当前管理员。新建和编辑有「提交 DDL 须选择服务」，默认关闭；见上文「多租户」和 [PRD 工单](prd/03-tickets.md) |
| 用户管理 | `/config/users` | 本地用户、角色、启用与禁用（平台级）。可按用户名搜索；底部分页可改每页条数；列表展示时去掉显示名里的工号前缀。登录名是 admin，或平台角色是管理员、平台管理员、超级管理员时，不在当前租户的用户显示其已加入租户的角色；其它登录人仍显示「非本租户成员」。这里仍只能修改当前租户的角色 |
| 角色授权 | `/config/roles` | 为角色勾选页面和操作。勾选操作会带上所属页面；取消页面会取消其下操作 |
| 菜单管理 | `/config/menus` | 维护侧栏页面与操作权限节点 |
| 登录日志 | `/config/login-logs` | 登录成功与失败记录 |
| 登录会话 | `/config/login-sessions` | 以 Redis 为准展示仍有效的登录。有效期内再次访问会把过期时间续到当前时间 + 会话 TTL（默认 1 天）；到期后需重新登录。与闲置退出是两套规则 |
| 客户端访问授权 | `/config/client-access` | 管理员开通本地 AI / CLI / MCP 访问（从平台用户列表选择登录名）。可填可访问租户，留空仍查该用户已加入的全部租户。接口审计。见 [client-access.md](client-access.md)、[CLI 操作](client-access-cli.md) |
| 我的访问令牌 | `/config/my-access-tokens` | 用户签发与吊销个人访问令牌（PAT），并下载与本平台一致的 keeplus。新令牌最长 90 天。MCP 与 CLI 的查询目录包含授权允许的已加入租户里可见的库，并带上绑定域名；同名库用「域名/库名」指定。执行时用放行该库的成员租户取所属实例，查询审计也记下这个租户。单次最多 500 行，不能用 OFFSET 翻页，不能执行 COPY、OUTFILE 等导出。浏览器查询页仍只看当前租户。登录后 Cursor 与 Codex 按工作区说明做只读查询。见 [client-access-cli.md](client-access-cli.md) |
| 认证配置 | `/config/ldap` | LDAP、SSO、邮件、通知四个配置页 |
| 查询审计 | `/config/query-audits` | 数据库、Kafka、Redis 查询语句的审计检索；可按客户端类型筛选 |

## CMDB

DBA 域配置管理门面：统一目录（含 SR/部署/代理/账号/CDC）、关系拓扑（depth≤3）、影响分析、健康徽章、快照漂移、业务标签聚合与可选 Webhook。实例/库等仍在「数据库配置 / 配置中心」维护，CMDB 不改写工单上的 `instance_id`。详见 [CMDB 模块](cmdb.md)、[操作手册 · CMDB](ops-manual.md#41-cmdb-日常操作)。

| 页面 | 路径 | 说明 |
|------|------|------|
| 资产目录 | `/cmdb/assets` | 按类型浏览；健康徽章、业务标签、影响分析与快照 |
| 关系拓扑 | `/cmdb/topology` | 推导/手工关系；深度 1–3；影响分析 |
| 标签管理 | `/cmdb/tags` | 统一标签字典（原 `/config/tags` 跳转至此） |
| 发现登记 | `/cmdb/discover` | 监控/集群/Agent 候选、Live 库登记、质量概览与漂移 |
| 导入导出 | `/cmdb/import-export` | 实例 CSV/JSON |
| 变更审计 | `/cmdb/audit` | 实例/库等变更 before/after |
| 同步任务 | `/cmdb/sync` | Prometheus / 云标注 / HTTP 企业 CMDB 适配器（默认仅候选） |

## DNS 管理

解析记录、域与范围、节点、变更、解析测试与体检。数据全平台一份，权限按菜单控制。保存后写入 `hdns` 表并递增 `serials`，节点自行重载。集群部署可下发裁剪编译的 CoreDNS。方案见 [dns-plan.md](dns-plan.md)。变更可走 `dns_change` 工单，审批通过后自动执行。

| 页面 | 路径 | 说明 |
|------|------|------|
| 解析记录 | `/dns/records` | 主机记录的增删改、启停、导入 |
| 域与范围 | `/dns/zones` | 解析域、解析范围（名称 + 来源网段）与域策略 |
| 节点 | `/dns/nodes` | DNS 节点与指标 |
| 变更记录 | `/dns/changes` | 变更批次，可回滚 |
| 解析测试 | `/dns/tools` | 模拟与实查解析 |
| 解析体检 | `/dns/inspect` | 全量规则检查与实例比对 |

## 数据库配置

工单、查询和同步都依赖这里的登记数据。实例未登记、库未登记时提交会返回明确错误；所选审核人不在库/实例审批人名单中（有配置时）也会被拒绝。资源带 `tenant_id`；可见范围与审批人受多租户 ACL 约束（见 [tenancy.md](tenancy.md)）。

| 页面 | 路径 | 说明 |
|------|------|------|
| 实例管理 | `/config/instances?db_type=…` | 登记 PostgreSQL、MySQL 族、Kafka、Redis、主机等连接；按类型各开 Tab，每种类型可在角色授权里单独勾选，新补上的类型默认不勾；列表支持列排序与底部分页；域名/标签列表折叠；域名可多行粘贴并去重；可见范围（全局/私有）；审计下「指定租户」（可选目标）。**主机** Tab 支持「从监控同步」：扫描「监控目标注册」全部 endpoints，按规范化 IP/主机名去重后登记为 `db_type=host`。按标签 `idc` / `env` / `environment` 或采集器名匹配环境并带上绑定区域；新建写入区域、环境和标签，已有主机只补空项。SSH 默认 `sysadmin:22`、私有可见（当前用户），名称/审批人等不足项事后编辑补充 |
| 已登记库 | `/config/databases` | 登记业务库、审批人与可见范围；可按工单类型绑定审核人模版，也能批量绑定。列表可按**环境 / 域名 / 库名 / 租户**筛选（类型 Tab 数字随过滤栏变化），底部分页可改每页条数；域名按库自身绑定展示；tags 约定 `alias=`（查询树短名，兼容 `label=`）、`idc=`、`domain=`；审计下可单条或**批量指定归属租户**（不迁实例）；可**批量追加 / 撤销审核人**（并发写、差集可撤空；撤销会拆逗号粘连脏名；超时后复核；含划拨残留孤儿名）、批量设置可访问用户；可批量删除已登记库，不删实例 |
| 服务管理 | `/config/services` | 单独登记业务服务名称，可新建、查看、编辑、下线和删除，运行位置可空。支持按状态、授权状态、已授权租户和服务名称组合筛选。点击租户标签可查看该租户已获授权的服务。选「未授权」可查尚未授权给所选租户的服务，未选租户时查没有任何有效租户授权的服务。分页显示筛选后的总数。页面「同步」从已纳管集群读取 Deployment 和 Service 写入本地表，不在打开页面时现查；确认后最多等约 3 分钟。同名并入已有服务。末尾 `-v1` 收成一个名称，运行位置仍记原对象名。`-v2` 不同步进来，已有的 `-v2` 服务和运行位置会删掉，不改名保留。列表不显示运行位置。查看里列出运行位置。编辑不展示已同步的运行位置，「添加」为灰色，保存不删掉这些运行位置。`fe-` 开头、名称是 `fe`、以 `-fe` 结尾或中间有 `-fe-` 的不导入，`frontend` 和 `feature` 仍导入。再次同步不覆盖人工改过的名称、标识、负责人、说明和状态，也不调用 Kubernetes 写接口。未指定命名空间时跳过 `kube-system`、`kube-public`、`kube-node-lease`。页面可下载 CSV 或 JSON 模版再导入，同名跳过，不写运行位置，也不收版本后缀。查看随页面；新建、编辑、删除、同步、授权需在角色授权里单独勾，不自动勾给已有角色。列表显示所属租户和已授权租户。没勾选时批量按钮不可用。授权选一个目标租户，已授过的跳过；撤销只去掉该租户授权，服务还在。规则见 [PRD 资源配置](prd/14-resources.md) |
| 审核人模版 | `/config/approver-templates` | 本租户维护 DDL、DML、DQL、闪回的后续审批级别，以及云资产申请的全部级别。前四种的第一级库审核人不写在模版里。云资产申请只绑在租户上，不补库审批。未分类模版仍只覆盖前四种。租户、实例、已登记库可以按工单类型绑定 |
| 域名管理 | `/config/domains` | 全引擎统一域名资源；按类型一键同步（`UNIQUE(domain,db_type)` 隔离）；新域名默认归属默认租户；审计下单条/批量指定租户；可授权跨租只读；可单条或批量删除（同步从实例域名列表去掉，不删实例）。支持按环境、租户 Select 与域名/实例/环境关键字过滤。工单（DDL/DML/建库/权限申请/Redis/Kafka）与 Redis/Kafka 查询的地址按**本租户可见域名**列出；仅划拨域名即可查询父实例 |
| 账号管理 | `/config/accounts` | 登记供权限申请和执行使用的数据库账号（随库租户） |
| 审核规则 | `/config/review-rules` | DDL / DML 的 SQL 审核规则，以及 Redis 命令规则。含多语句分号校验 `SQLRequireSemicolon`；PostgreSQL 时间字段等多值规则见 [review-rules.md](review-rules.md) |

## 配置中心

| 页面 | 路径 | 说明 |
|------|------|------|
| 全局参数 | `/config/args` | 审批开关、默认审批人、SQL 约束、登录空闲时长、水印等 |
| 系统通知 | `/config/system-notice` | 平台级登录弹框：标题/正文、启停、展示模式（每次登录 / 仅一次 / 版本变更时）；用户可确认不再提示（按模式与版本）。可开启「发版冻结」拦截工单类提交并展示自定义提示 |
| 区域管理 | `/config/regions` | 机房或区域，并可绑定环境 |
| 环境管理 | `/config/environments` | 生产、测试等环境 |
| 执行器 | `/config/sql-executors` | 从平台 Agent 下发成功的记录登记 SQL 执行器并绑定环境，地址自动带出，本页不填账号密码。可停止远端进程、重新下发；删除默认先停远端。`ticket_local_idc` 中的环境在本进程直连，其余已绑定环境把 DDL/DML/DQL 导出下发到执行器（DQL 走 `/v1/sql/export-jobs`）；CDC 加表可选表可走同步 `/v1/sql/meta`（只读目录，不影响 jobs/export）。一体包、后端包与 Docker 镜像均含 `deploy/sql-agent/bin/sql-agent`；海外就近须用含 meta 的版本重下发。旧执行器缺 `/v1/sql/meta` 时提示升级而非「没有这个任务」；批量「可加 N/M 父」表示父任务覆盖（非分表片数），Tooltip 列出缺表/占用的 SourceDB |
| 云账号 | `/config/cloud-accounts` | 登记云厂商密钥，供云资源同步与变更 |
| 连接器 | `/config/connectors` | CDC、迁移等外部组件的连接信息。可按环境、Kafka 地址、Debezium 地址筛选 |
| 平台 Agent | `/config/agents` | 平台级执行面登记 / 下发；备份、RDB、高可用按归属引用 |
| FE 管理 | `/config/fe-admin` | StarRocks FE 运维凭据；「从监控同步」拉取任务/环境/域名/全部 FE 节点，账号密码事后编辑补全 |
| 定时任务 | `/config/scheduled-jobs` | 平台周期任务统一管理：启停、改调度、立即执行、执行史、多副本租约；业务侧备份/归档/CMDB/迁移调度聚合深链（不替代海豚工作流） |
| 对象存储 | `/config/oss` | 按环境 + 云产品维护；分片上传/断点续传/后台 SHA-256 校验。详见 [oss-upload.md](oss-upload.md) |

## 使用上的共同约束

- 目标库必须先在「实例管理 / 已登记库」登记，并指定审批人。
- 页面能否打开、按钮能否点击，由**当前租户**成员角色上的菜单和操作权限决定（平台治理页除外）。版本新增的菜单会出现在角色授权里，默认不勾选；已经保存的勾选不会因重启被补上或取消。首次安装仍按初始角色授权。
- 业务请求须带活跃租户（JWT `tid` / `X-Tenant-Id`）；无租户时前端进入选租户页。
- CDC、迁移、海豚、StarRocks 的外部地址未配置时，相关任务可以保存，真正执行或打开控制台时返回未配置，而不是进程异常退出。
- 元数据存在本系统的 PostgreSQL 中，启动时按 `schema_version` / `seed_version` 引导建表与种子；敏感连接信息可放 Nacos，见 [nacos-config.md](nacos-config.md)。
