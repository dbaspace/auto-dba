package keepluscli

import (
	"os"
	"path/filepath"
	"strings"
)

const queryInstructions = `用户用自然语言询问数据库中的数据时，按下面做：

1. 先看工作区 ` + "`.keeplus.yaml`" + ` 的 ` + "`database`" + `。没有则执行 ` + "`keeplus catalog`" + `。目录里的 ` + "`domains`" + ` 是绑定域名。用户给出域名和库名时，用 ` + "`域名/库名`" + ` 作为 ` + "`--database`" + `，例如 ` + "`dorisdb.report.bj.restosuite.cn/db_ods`" + `。库名只有一个时仍可直接用库名或 id。只给出域名且该域名下有多个库时，列出库名，不要自行挑选。同名库多于一个且没有域名能分开时，先向用户确认。
2. 把问题写成只读 SQL。` + "`SELECT`" + ` 和 ` + "`WITH`" + ` 必须在语句末尾自带正数 ` + "`LIMIT`" + `，不要写 ` + "`OFFSET`" + `，也不要使用 ` + "`COPY`" + ` 或 ` + "`INTO OUTFILE`" + `。直接从基表 ` + "`SELECT *`" + ` 会被拒绝。` + "`SELECT *`" + ` 包一层已经写明列的子查询可以。列名或表达式里出现脱敏列会被拒绝。` + "`current_database()`" + `、` + "`version()`" + ` 这类不引用脱敏列的函数可以执行。
3. 执行 ` + "`keeplus query --database <库名、id 或 域名/库名> --sql \"<语句>\"`" + `，把表格结果回答在对话里。
4. 需要表名时先执行 ` + "`keeplus tables --database <库名、id 或 域名/库名>`" + `。
5. 不要读取 ` + "`~/.keeplus/config.yaml`" + `，不要在对话或仓库里写出访问令牌。
6. 不要执行 INSERT、UPDATE、DELETE 或 DDL。
7. 用户要比较两个环境的库或表结构时，执行 ` + "`keeplus compare --left <环境或域名>/<库名> --right <环境或域名>/<库名>`" + `。` + "`--left`" + ` 是源，` + "`--right`" + ` 是目标。只比一张表或一个前缀时加上 ` + "`--tables`" + `。信息不完整时先按命令返回的用法补全，不要改用 ` + "`information_schema`" + ` 自己拼。分表数量不同仍按前缀比较。默认只看差异摘要；需要修复 SQL 时加 ` + "`--sql`" + `，不要执行这段 SQL。摘要写明是列还是索引，带上列名和两边定义。索引名字不同不算差异。不要概括成「结构不一样」或「结构不一致」。
`

const workspaceRule = `---
description: 用 keeplus 把提问写成只读 SQL 并执行
alwaysApply: true
---

` + queryInstructions

const agentsBegin = "<!-- keeplus-query -->"
const agentsEnd = "<!-- /keeplus-query -->"

const agentsSection = agentsBegin + `
用 keeplus 把提问写成只读 SQL 并执行。

` + queryInstructions + agentsEnd + "\n"

// WriteWorkspaceRule 写入 Cursor 规则，并在 AGENTS.md 中更新 Codex 使用的同一段说明。
func WriteWorkspaceRule(workspace string) error {
	dir := filepath.Join(workspace, ".cursor", "rules")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "keeplus-query.mdc"), []byte(workspaceRule), 0o644); err != nil {
		return err
	}
	return writeAgentsSection(filepath.Join(workspace, "AGENTS.md"))
}

func writeAgentsSection(path string) error {
	existing := ""
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		existing = string(raw)
	}
	next := mergeAgentsSection(existing, agentsSection)
	return os.WriteFile(path, []byte(next), 0o644)
}

func mergeAgentsSection(existing, section string) string {
	begin := strings.Index(existing, agentsBegin)
	if begin < 0 {
		if existing == "" {
			return section
		}
		if !strings.HasSuffix(existing, "\n") {
			existing += "\n"
		}
		if !strings.HasSuffix(existing, "\n\n") {
			existing += "\n"
		}
		return existing + section
	}
	rest := existing[begin+len(agentsBegin):]
	endRel := strings.Index(rest, agentsEnd)
	if endRel < 0 {
		return existing[:begin] + section
	}
	tail := rest[endRel+len(agentsEnd):]
	if len(tail) > 0 && tail[0] == '\n' {
		tail = tail[1:]
	}
	return existing[:begin] + section + tail
}
