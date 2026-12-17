# KeePlus / auto-dba v1.12.227

相对 v1.12.226。ClickHouse 可按协议直连 Native TCP 或 HTTP，不再把 9000 一律改写成 8123。

## ClickHouse

- 登记和编辑实例时可选自动识别、Native TCP、Native TLS、HTTP、HTTPS。
- 自动识别只接受 9000、9440、8123、8443。9009 和非标准端口必须手动选协议。
- 已有实例没有协议标记时仍走原来的 HTTP 端口映射，编辑时可改成直连 9000。
- 协议记在实例标签 `clickhouse_protocol`，标签列不再展示这一条。

本次未改 Agent 协议与行为，一体包仍含本版构建的全部 Agent 二进制。仅升级平台即可，无需重下发 Agent。

## 打包与发版

```bash
STAMP=v1.12.227 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。本次没有元库表结构变更。
