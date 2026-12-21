package cdc

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// SHOW CREATE on StarRocks 3.2 returns the inner JSON quotes unescaped.
var mappingPaths = regexp.MustCompile(`(?is)"jsonpaths"\s*=\s*"(\[.*?\]|)"\s*(?:[,)]|$)`)

var mappingStart = regexp.MustCompile("(?i)\\bCOLUMNS\\s*\\(")

// Split only the top level of COLUMNS, preserving quoted paths and nested expressions.
func mappingParts(create string) ([]string, error) {
	pos := mappingStart.FindStringIndex(create)
	if pos == nil {
		return nil, fmt.Errorf("未找到显式 COLUMNS")
	}
	start := pos[1]
	var parts []string
	depth := 0
	var quote byte
	for i := start; i < len(create); i++ {
		ch := create[i]
		if quote != 0 {
			if ch == '\\' {
				i++
			} else if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '\'', '"', '`':
			quote = ch
		case '(':
			depth++
		case ')', ',':
			if depth == 0 {
				part := strings.TrimSpace(create[start:i])
				if part == "" {
					return nil, fmt.Errorf("列映射为空")
				}
				parts = append(parts, part)
				if ch == ')' {
					return parts, nil
				}
				start = i + 1
			} else if ch == ')' {
				depth--
			}
		case ';':
			return nil, fmt.Errorf("列映射包含额外语句")
		}
	}
	return nil, fmt.Errorf("列映射不完整")
}

func mappingNames(parts []string) map[string]bool {
	names := map[string]bool{}
	for _, expr := range parts {
		key, _, _ := strings.Cut(expr, "=")
		names[strings.ToLower(strings.Trim(strings.TrimSpace(key), "`"))] = true
	}
	return names
}

// Keep live mappings, including custom transforms. Payload modes reuse the
// existing envelope paths; changing jsonpaths would reorder positional inputs.
func BuildAlterRoutineLoadSQL(db, name, create string, in AlterRLInput, add []SchemaDiffColumn) (string, error) {
	parts, err := mappingParts(create)
	if err != nil {
		return "", err
	}
	format, err := sharedMappingFormat([]AlterRLInput{in}, create, parts)
	if err != nil {
		return "", err
	}
	return buildAlterMapping(db, name, parts, format, add)
}

func buildAlterMapping(db, name string, parts []string, in TaskMessageFormat, add []SchemaDiffColumn) (string, error) {
	names := mappingNames(parts)
	raw := in.SchemaMode == "without_schema"
	flat := raw && in.Mode == ModeAfterOnly
	var inputs, assign []string
	for _, col := range selectedAlterColumns(add) {
		if !rlNameRE.MatchString(col.Name) || isSRTableMetaName(col.Name) {
			return "", fmt.Errorf("不支持自动映射列 %s", col.Name)
		}
		k := strings.ToLower(col.Name)
		if names[k] {
			if !flat {
				for _, part := range parts {
					if !strings.Contains(part, "=") && strings.EqualFold(strings.Trim(part, "`"), k) {
						return "", fmt.Errorf("新增字段 %s 与现有 JSONPaths 输入列冲突", col.Name)
					}
				}
			}
			continue
		}
		names[k] = true
		c := pgCol{Name: col.Name, DataType: col.PGType, UDT: col.PGType, IsNullable: col.Nullable}
		if flat {
			inputs = append(inputs, c.Name)
			assign = append(assign, unwrapAssignments([]pgCol{c})...)
		} else {
			path := "$."
			if !raw && in.Mode == ModeBeforeAfter {
				path = "$.after."
			}
			assign = append(assign, payloadExprFrom(c, in.InputColumn, path+c.Name))
		}
	}
	if len(inputs)+len(assign) == 0 {
		return "", nil
	}
	idx := 0
	for idx < len(parts) && !strings.Contains(parts[idx], "=") {
		idx++
	}
	merged := append([]string{}, parts[:idx]...)
	merged = append(merged, inputs...)
	merged = append(merged, parts[idx:]...)
	merged = append(merged, assign...)
	return fmt.Sprintf("ALTER ROUTINE LOAD FOR %s COLUMNS(%s);", rlQualified(db, name), strings.Join(merged, ", ")), nil
}

func rlQualified(db, name string) string {
	return fmt.Sprintf("`%s`.`%s`", strings.ReplaceAll(db, "`", "``"), name)
}

func (p *AlterRLPlan) prepare(ctx context.Context, db *sql.DB, target, table string, jobs []TargetRoutineLoad, members []AlterRLInput, cols []SchemaDiffColumn) error {
	if !ValidRoutineLoadName(p.Name) || strings.Contains(target, "`") {
		return fmt.Errorf("作业名或库名不支持")
	}
	for _, job := range jobs {
		if !strings.EqualFold(job.Name, p.Name) || !RoutineLoadActive(job.State) {
			continue
		}
		if p.job.Name != "" || !strings.EqualFold(job.Table, table) {
			return fmt.Errorf("作业不唯一或目标表不匹配")
		}
		p.job = job
	}
	if p.job.JobID == "" {
		return fmt.Errorf("未找到有效作业 ID")
	}
	for _, topic := range p.Topics {
		if !containsFold(p.job.Topics, topic) {
			return fmt.Errorf("实际订阅未包含预期 topic %s，请核对绑定", topic)
		}
	}
	for _, c := range selectedAlterColumns(cols) {
		if c.NotNull && len(c.ShardMissing) > 0 {
			return fmt.Errorf("分表缺少非空列 %s，请先统一结构", c.Name)
		}
	}
	create, err := ShowCreateRoutineLoad(ctx, db, target, p.Name)
	if err != nil {
		return err
	}
	parts, err := mappingParts(create)
	if err != nil {
		return err
	}
	p.Format, err = sharedMappingFormat(members, create, parts)
	if err != nil {
		return fmt.Errorf("目标表 %s.%s：%w", target, table, err)
	}
	stmt, err := buildAlterMapping(target, p.Name, parts, p.Format, cols)
	if err != nil {
		return err
	}
	p.protected = protectedSettings(create, p.Format.JSONPaths)
	p.before = strings.Join(parts, ", ")
	p.after = p.before
	if stmt != "" {
		next, err := mappingParts(stmt)
		if err != nil {
			return err
		}
		seen := mappingNames(parts)
		for _, col := range selectedAlterColumns(cols) {
			k := strings.ToLower(col.Name)
			if !seen[k] {
				p.AddedColumns = append(p.AddedColumns, col.Name)
				seen[k] = true
			}
		}
		p.after = strings.Join(next, ", ")
		p.AlterSQL = stmt
		if p.job.State != "PAUSED" {
			p.PauseSQL = "PAUSE ROUTINE LOAD FOR " + rlQualified(target, p.Name) + ";"
			p.ResumeSQL = "RESUME ROUTINE LOAD FOR " + rlQualified(target, p.Name) + ";"
		}
	}
	return nil
}

func AlterSteps(plans []AlterRLPlan, alter, check string) ([]string, error) {
	if len(plans) == 0 {
		return nil, fmt.Errorf("缺少 Routine Load")
	}
	var steps []string
	for _, p := range plans {
		if p.Problem != "" {
			return nil, fmt.Errorf("%s: %s", p.Name, p.Problem)
		}
		if p.PauseSQL != "" {
			steps = append(steps, p.PauseSQL)
		}
	}
	if alter != "" {
		steps = append(steps, alter, "-- 确认加列完成后继续："+check)
	}
	for _, p := range plans {
		if p.AlterSQL != "" {
			steps = append(steps, p.AlterSQL)
		}
	}
	for _, p := range plans {
		if p.ResumeSQL != "" {
			steps = append(steps, "-- 核对作业 ID、JSONPaths、原有映射、Topic、消费组和分区位点后恢复", p.ResumeSQL)
		}
	}
	return steps, nil
}

// SHOW CREATE may reformat whitespace and quote identifiers after an ALTER.
// Keep literals intact, including spaces and case inside JSON paths.
var mappingTokens = regexp.MustCompile("`[A-Za-z_][A-Za-z_0-9]*`|" + `'(?:''|\\.|[^'\\])*'|"(?:""|\\.|[^"\\])*"|[a-zA-Z_0-9]+|[^\s]`)

func sameMapping(a, b string) bool {
	if a == b {
		return true
	}
	return slices.EqualFunc(mappingTokens.FindAllString(a, -1), mappingTokens.FindAllString(b, -1), func(x, y string) bool {
		return strings.Trim(x, "`") == strings.Trim(y, "`")
	})
}
