# KeePlus / auto-dba v1.12.179

相对 [v1.12.178](changelog-v1.12.178.md)。增加 `keeplus` 命令行。CDC 加表在消息格式为空时按不带 Schema 创建 Routine Load。

## keeplus

- `keeplus auth login --url` 验证目录成功后，把地址和令牌写到 `~/.keeplus/config.yaml`，并在当前工作区写入 `.cursor/rules/keeplus-query.mdc`。验证失败不保存。
- 支持 `catalog`、`tables`、`query`、`instances`、`redis`、`kafka`，以及可用 `\mode` 切换的 `shell`。
- 目录接口增加 `engine=redis` 或 `engine=kafka`，列出当前用户可见的对应实例。不传或 `sql` 仍是原来的 SQL 目录。
- 一体包和后端包含 `bin/keeplus`。用法见 [client-access-cli.md](client-access-cli.md)。

## CDC Routine Load

- 消息格式为空时按不带 Schema 建语句，与页面和连接器默认一致。只有明确的 `with_schema` 才使用 `jsonpaths=$.payload` 和 `get_json_string(payload,'$.列')`。
- 从发布加表时，子任务写入父任务的 `message_schema_mode`；父任务没写时用连接器上的格式。
- 已经建错的作业不会自动改写。部署本版并重启平台后，重新执行该加表，或按新语句重建这条 Routine Load。

没有表结构变更。请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。

## 打包与发版

```bash
STAMP=v1.12.179 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。
