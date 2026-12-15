# Git / Harness 的 SQL 版本门禁

KeePlus 已能按逻辑 SHA256 对照测试和生产的 DDL。页面「DDL 版本管理」只给登录后的人看，不拦截发布。Git 仓库里的 Harness 另走下面这组只读接口：接口回答能不能过，流水线自己失败退出。

不改工单，不写落地记录，不返回 SQL 正文。个人访问令牌不能调用。DML、DQL 可以按工单号查状态，不进入发布挡住列表。

生产范围用现有环境档。未配置 `ticket.env_groups` 时，编码不含 `test` / `dev`、也不等于 `uat` 的算生产。页面对照规则见 [ticket-version.md](ticket-version.md)。

令牌不是平台签发的，页面上也没有申请入口，和个人访问令牌无关。运维自己生成一串密钥，写进 Nacos 或本地 YAML 的 `gate.token`。Git 仓库把同一串配成流水线密钥（文档示例里的 `GATE_TOKEN`），请求时放到 `X-Gate-Token`。两边必须一致。留空时接口一律 401。热更后下一请求生效。配置位置见 [nacos-config.md](nacos-config.md)。

## 本项目怎么使用门禁

查询接口已经接好：`GET /api/v1/gates/ddl-release` 和 `GET /api/v1/gates/tickets/:ticket_no`。只读，不改工单。本项目不保存子仓的 Git 地址，也不按子仓名查询。

子仓已经在 Harness 门禁里。子仓那条流水线 run 时调用上面的接口。本仓库根目录的 `.gitlab-ci.yml` 不作为门禁配置。本项目和 Saturn 无关，只按运维仓两条规则决定参数：

- 合并前看 Gate 1（迁移或含 DDL 的 SQL 是否配对了回滚）。它通过只说明有 DDL 时回滚配对了，并不表示这一版没有 DDL，也不会给出工单号。工单号仍由这次 run 传入。留空并带上该子仓的 commit，表示当前版本无 DDL。填了工单号就加 `expect=approved`。
- 发布前看发布记录里的「是否含数据库变更」。填否只传版本号。填是传该子仓的工单号，走默认的已执行检查。要限定生产环境时，`env_codes` 只写本项目环境管理里的编码。

证据记下接口返回的 `message`、工单号和 `checked_at`。不贴令牌。

## 流水线怎么判断

基址记为 `KEEPPLUS`，例如 `https://keeplus.example.com`。令牌放请求头 `X-Gate-Token`，或 `Authorization: Bearer <令牌>`。

| 结果 | 流水线 |
| --- | --- |
| 连不上、超时、401、5xx，以及其它非 200 | 失败。日志写「门禁不可用」。没应答不能当成通过 |
| HTTP 200 且 `blocking` 为 true | 失败。把 `message` 打进日志 |
| HTTP 200 且 `blocking` 为 false | 继续 |

不要用 4xx 表示「生产还没做」。结构还没落地时仍然是 200，靠 `blocking` 区分。401 只表示令牌没带、带错，或误用了个人访问令牌。`gate.token` 留空时一律 401。

```bash
resp=$(curl -sS -m 30 -w '\n%{http_code}' \
  -H "X-Gate-Token: ${GATE_TOKEN}" \
  --get "${KEEPPLUS}/api/v1/gates/ddl-release" \
  --data-urlencode "ticket_no=${TICKET_NO}" \
  --data-urlencode "release_version=${RELEASE_TAG}") || {
  echo "门禁不可用"
  exit 1
}
code=$(printf '%s\n' "$resp" | tail -n 1)
body=$(printf '%s\n' "$resp" | sed '$d')
if [ "$code" != "200" ]; then
  echo "门禁不可用"
  printf '%s\n' "$body"
  exit 1
fi
python3 - "$body" <<'PY'
import json, sys
doc = json.loads(sys.argv[1])
print(doc.get("message", ""))
sys.exit(1 if doc.get("blocking") else 0)
PY
```

## 公共 release

发布时要确认生产已经执行。不传 `expect` 时就是这个检查。

挡住：未提交、已提交未执行、部分执行。

不挡：已执行、历史已执行。历史已执行是功能上线前已经执行、没有逐库落地记录的旧单，避免它把以后每一次发布都拦住。

```bash
curl -sS -H "X-Gate-Token: ${GATE_TOKEN}" \
  --get "${KEEPPLUS}/api/v1/gates/ddl-release" \
  --data-urlencode "ticket_no=Te4048ab00caca" \
  --data-urlencode "release_version=${RELEASE_TAG}" \
  --data-urlencode "env_codes=frankfurt"
```

`release_version` 用流水线已有的 tag 或 commit，标明这一次发的是哪个版本。`env_codes` 用逗号分隔这次要发的生产环境，例如只发 `frankfurt`。不传则对照全部生产档。

指定了工单号、逻辑 SHA、库或前缀，却没有对上的测试 DDL 时，按未提交挡住，不返回空列表放行。

## 这一版没有 DDL

Git 仓库知道这一版有没有结构变更。没有 DDL 时只传版本号，不传工单号、逻辑 SHA、库或前缀：

```bash
curl -sS -H "X-Gate-Token: ${GATE_TOKEN}" \
  --get "${KEEPPLUS}/api/v1/gates/ddl-release" \
  --data-urlencode "release_version=${RELEASE_TAG}"
```

返回 `blocking: false`，`message` 为「当前版本无 DDL：」加上这个版本号。不要求测试或生产有 DDL 工单。

版本号和检查范围都没有时挡住，说明是「未指定检查范围」。漏参不能放行。已经带了工单、逻辑 SHA 或库时，版本号只出现在正文和调用记录里，不能把未提交、未执行或部分执行改成通过。

## 提交到仓库、准备合并

合并这一步只确认「这一版该有的 DDL 工单已经审过」。生产这时候通常还没执行，所以不要用默认的 `executed`，否则「已提交未执行」会把这次合并挡住。

这一步放在子仓已有的 Harness 合并门禁里，不要加在公共 release 上。公共 release 仍按上面的已执行检查。

### 仓库里配什么

| 名字 | 放哪里 | 值 |
| --- | --- | --- |
| `GATE_TOKEN` | 仓库或 Harness 的密钥，不进 Git | 与 KeePlus 测试环境 Nacos `gate.token` 相同的那一串 |
| `KEEPPLUS` | 流水线变量 | KeePlus 地址，例如 `https://keeplus.example.com`，不要末尾斜杠 |
| `RELEASE_VERSION` | 流水线自动带上 | 当前提交的 commit。Harness 里用这次构建的 commit SHA |
| `TICKET_NO` | 提交人在这次流水线填写，或写在本次提交里 | 有 DDL 时填测试环境工单号，例如 `Te4048ab00caca`。这一版没有 DDL 就留空 |

令牌只配在密钥里。流水线日志不要打印 `GATE_TOKEN`。

### 流水线脚本

有工单号就按已审检查；没有工单号就声明这一版没有 DDL。范围和版本号都空着会失败。

```bash
set -eu
if [ -z "${KEEPPLUS:-}" ] || [ -z "${GATE_TOKEN:-}" ] || [ -z "${RELEASE_VERSION:-}" ]; then
  echo "门禁不可用：未配置 KEEPPLUS、GATE_TOKEN 或 RELEASE_VERSION"
  exit 1
fi
args=(--data-urlencode "release_version=${RELEASE_VERSION}")
if [ -n "${TICKET_NO:-}" ]; then
  args+=(--data-urlencode "ticket_no=${TICKET_NO}" --data-urlencode "expect=approved")
fi
resp=$(curl -sS -m 30 -w '\n%{http_code}' \
  -H "X-Gate-Token: ${GATE_TOKEN}" \
  --get "${KEEPPLUS}/api/v1/gates/ddl-release" \
  "${args[@]}") || {
  echo "门禁不可用"
  exit 1
}
code=$(printf '%s\n' "$resp" | tail -n 1)
body=$(printf '%s\n' "$resp" | sed '$d')
if [ "$code" != "200" ]; then
  echo "门禁不可用"
  printf '%s\n' "$body"
  exit 1
fi
python3 - "$body" <<'PY'
import json, sys
doc = json.loads(sys.argv[1])
print(doc.get("message", ""))
sys.exit(1 if doc.get("blocking") else 0)
PY
```

### 提交人怎么填

这一版没有结构变更：`TICKET_NO` 留空。接口返回「当前版本无 DDL：」加上这次 commit，合并继续。不要求 KeePlus 里有 DDL 工单。

这一版有 DDL：先在 KeePlus 测试环境提交 DDL，等当前 SQL 版本审批通过，再把工单号填进 `TICKET_NO`。合并时 `expect=approved`：

- 工单不存在、还没审、或已驳回：流水线失败，日志里是接口返回的 `message`。
- 已审、生产还没执行：放行。生产是否执行留到公共 release，那一步不要带 `expect=approved`。

工单号要和这次提交对得上。只写了版本号、同时又写了工单号时，版本号不能把未审改成通过。分库分表和页面不一致时，再按下面的形态参数补 `source_shape`、`target_shape`。不传形态就按工单自己的分片设置。

## 查一张工单

```bash
curl -sS -H "X-Gate-Token: ${GATE_TOKEN}" \
  "${KEEPPLUS}/api/v1/gates/tickets/Te4048ab00caca"
```

返回工单类型、状态、当前版本号、审定状态、落地状态和逻辑 SHA256。工单不存在时仍是 HTTP 200，`status` 为空，`message` 为「工单不存在」，`blocking` 为 true。DML、DQL 的 `blocking` 为 false，说明里写明该类型不挡发布。

## 查询参数

`GET /api/v1/gates/ddl-release`：

| 参数 | 作用 |
| --- | --- |
| `ticket_no` | 指定一张工单。和逻辑 SHA、库、前缀至少要有一项，除非这条调用是在声明当前版本无 DDL |
| `logical_sha` | 页面「DDL 版本管理」里的逻辑 SHA256 |
| `db_name` | 指定库名 |
| `db_prefix` | 分库前缀 |
| `table_prefix` | 分表前缀 |
| `target_db` | 目标库。单库多分表时用它 |
| `target_table` | 目标那一张表。源端分库分表、目标分库单表时用它 |
| `source_shape` | 源端形态。不传则用工单自己的分片设置 |
| `target_shape` | 目标形态。不传则用工单自己的分片设置 |
| `env_codes` | 本次发布的生产环境编码，逗号分隔 |
| `release_version` | 当前版本，tag 或 commit |
| `expect` | `executed`（默认）或 `approved` |

形态取值：`exact`（指定库）、`shard_db_table`（分库分表，也用于目标多库多分表）、`shard_db`（分库单表）、`single_db_multi_table`（单库多分表）。中文「指定库」「分库分表」「分库单表」「单库多分表」同样可以。

| 场景 | 怎么传 |
| --- | --- |
| 指定库 | `source_shape=exact`，加上 `db_name`。不剥库名和表名。库名不同又不是数字后缀时，算未提交 |
| 源端分库分表，目标分库单表 | `source_shape=shard_db_table`，`target_shape=shard_db`，加上 `db_prefix`、`table_prefix`、`target_table`。源端收成的逻辑表名要对上这张目标表 |
| 目标单库多分表 | `target_shape=single_db_multi_table`，加上 `target_db`、`table_prefix`。库名不剥，表按前缀收成同一逻辑表 |
| 目标多库多分表 | `target_shape=shard_db_table`，加上 `db_prefix`、`table_prefix`。16 张表和 64 张表、库个数不同，仍是同一次变更 |

给出的前缀对不上语句里的库名或表名时，该条标未提交，不按名字猜测。库个数和表张数不进入逻辑 SHA256。

## 返回正文

`ddl-release` 成功时：

| 字段 | 含义 |
| --- | --- |
| `blocking` | 有任一条要挡时为 true。流水线只看这一字段 |
| `message` | 一整句中文，可直接打进日志。例如「生产未提交：Te4048ab00caca」「当前版本无 DDL：v1.2.3」 |
| `release_version` | 调用方传入的版本；没传则为空 |
| `expect` | 实际使用的检查方式 |
| `checked_at` | 这次检查的时间 |
| `items` | 每一条对照 |

`items` 里每条含 `conclusion`、`blocking`、`message`、`logical_sha`、`test_ticket_no`、`test_status`、`prod_ticket_no`、`prod_status`、`review_status`、`land_status`、`source_shape`、`target_shape`、`prod_done`、`prod_scope`、`prod_instances`、`databases`。没有生产工单时 `prod_ticket_no` 为空，`conclusion` 为未提交。同一逻辑 SHA 对上多张生产单时，落地和 `blocking` 按全部生产单一起算：落地表有记录，或某张已执行生产单的执行结果里该库成功，都算落地。先失败后成功不再整条停在「生产已提交未执行」。`prod_ticket_no` 优先取已执行的那张。测试和生产全部已执行、版本号都是 0、又没有落地记录时，仍是历史已执行，不拦截。`databases` 最多 50 条；被截掉的条数在 `databases_omitted`，是否挡发布仍按完整的 `prod_done` / `prod_scope`。响应不含服务名称，服务也不改变 `blocking`。页面上的服务列和结论口径见 [ticket-version.md](ticket-version.md)。

按工单号查询的正文字段：`ticket_no`、`issue_type`、`status`、`current_version_no`、`review_status`、`land_status`、`logical_sha`、`message`、`blocking`、`expect`、`release_version`、`checked_at`。

每次调用记下时间、版本号、`expect`、是否挡住和说明。不记录令牌。
