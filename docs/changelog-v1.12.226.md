# KeePlus / auto-dba v1.12.226

相对 v1.12.225。ClickHouse 实例可以不填密码，已保存的密码也可以单独清除。

## ClickHouse 实例

- 账号留空时按 `default` 登记。新建和修改都可以不填密码。
- 已保存密码时，留空表示保留原密码；勾选清除后去掉密码，不能同时再填新密码。
- 测试连接使用同一套账号和密码意图，清除只用于本次测试，不会写回实例。
- 原生端口 9000、9009、9440 的测试连接和查询改走 HTTP 8123。其它端口仍用填写的端口。空密码不再发送 `X-ClickHouse-Key`。
- MySQL、PostgreSQL、TiDB、StarRocks 仍必须填写密码。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.226 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。本次没有元库表结构变更。
