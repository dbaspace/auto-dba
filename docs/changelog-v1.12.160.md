# KeePlus / auto-dba v1.12.160

相对 [v1.12.159](changelog-v1.12.159.md)。StarRocks 报没有 Routine Load 任务时，再查早期短名。

## CDC

- 查询 Routine Load 时，除「不存在」「unknown」外，也把「does not exist」「not found」「no job」视为任务缺失。
- 结果集返回这类错误时同样视为缺失，再回退查询早期 `rl_表名`，避免旧任务被标成查询失败。

## 打包与发版

```bash
STAMP=v1.12.160 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制。本次未改 Agent 协议，不必仅为本次重下发执行器。Routine Load 状态在平台侧，请重启平台。
