package keepluscli

import (
	"os"
	"path/filepath"
)

const workspaceRule = `---
description: 用 keeplus 把提问写成只读 SQL 并执行
alwaysApply: true
---

用户用自然语言询问数据库中的数据时，按下面做：

1. 先看工作区 ` + "`.keeplus.yaml`" + ` 的 ` + "`database`" + `。没有则执行 ` + "`keeplus catalog`" + `。同名库多于一个时，先向用户确认。
2. 把问题写成只读 SQL。` + "`SELECT`" + ` 和 ` + "`WITH`" + ` 必须在语句末尾自带正数 ` + "`LIMIT`" + `。
3. 执行 ` + "`keeplus query --database <库> --sql \"<语句>\"`" + `，把表格结果回答在对话里。
4. 需要表名时先执行 ` + "`keeplus tables --database <库>`" + `。
5. 不要读取 ` + "`~/.keeplus/config.yaml`" + `，不要在对话或仓库里写出访问令牌。
6. 不要执行 INSERT、UPDATE、DELETE 或 DDL。
`

// WriteWorkspaceRule 在工作区写入给 AI 使用的查询规则。已有同名文件时只覆盖这一份。
func WriteWorkspaceRule(workspace string) error {
	dir := filepath.Join(workspace, ".cursor", "rules")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "keeplus-query.mdc"), []byte(workspaceRule), 0o644)
}
