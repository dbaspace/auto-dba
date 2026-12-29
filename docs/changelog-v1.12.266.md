# KeePlus / auto-dba v1.12.266

相对 v1.12.265。PAT 可按获批范围查询指定目录的主机日志。这项能力默认关闭，未配置 `host_logs.policy_file` 时现有普通 PAT、CLI、MCP 和旧 Agent 端口保持原用法。

## 主机日志查询

- 查询走 `POST /api/v1/query/host-logs`。平台只接收文件别名、时间、级别、事件码和受限统计，不提供目录浏览、原文下载或命令执行。
- 独立日志 PAT 使用范围 `host_log.read`，令牌前缀为 `adba_pat_log_`。它不能进入普通查询、审批或管理接口。
- 已有业务 PAT 可通过 `POST /api/v1/client-access/host-log-preview` 和 `mode=bind_host_log` 单独申请日志读取。终审只写附加授权，不改原令牌的值、权限和有效期。
- 访问日志不记录该查询和预览的请求正文、查询串或请求头。

## 启用与 Agent

- 平台配置增加 `host_logs.policy_file`。策略缺失、损坏或未批准审计时拒绝查询。
- 说明见 [pat-host-logs.md](pat-host-logs.md) 和 [pat-host-log-binding.md](pat-host-log-binding.md)。
- 本次改了 platform-agent：仅传入 `-log-read-config` 时进入独立只读日志模式，旧备份与 HA 端口不开放日志服务。启用主机日志时，须用本版包重下发 platform-agent。

本次未改元库表结构。一体包仍含本版构建的全部 Agent 二进制。

## 打包与发版

```bash
STAMP=v1.12.266 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。
