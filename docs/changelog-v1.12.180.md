# KeePlus / auto-dba v1.12.180

相对 [v1.12.179](changelog-v1.12.179.md)。「我的访问令牌」可下载与本平台一致的 keeplus。编辑用户时可以改当前租户角色。

## keeplus

- 令牌页按本机系统提供 macOS Intel、macOS Apple 芯片、Linux amd64、Linux arm64 四份下载。没有这些文件时，页面说明在仓库里自行编译。
- `keeplus auth login` 成功后，除 Cursor 规则外，还更新项目根目录 `AGENTS.md` 里的 keeplus 段落，已有的其它说明保留。Codex 按这一段做只读查询。
- 已经能打开数据查询的角色，启动后补上「我的访问令牌」。授权管理和查询审计仍只给管理员。

## 用户管理

- 进入某个租户后，编辑已是该租户成员的用户时，可同时修改租户角色。保存先写平台资料，再更新这个租户的成员角色。
- 不是本租户成员的，仍到租户管理里添加。没有管理租户成员权限时，这一项只读。

没有表结构变更。请重启平台。本次未改 Agent 行为，一体包仍含本版构建的全部 Agent 二进制。

## 打包与发版

```bash
STAMP=v1.12.180 ./scripts/pack_release.sh all
```

部署见 [deploy.md](deploy.md)。一体包含本版构建的全部 Agent 二进制，以及 `assets/keeplus/` 下四份命令。
