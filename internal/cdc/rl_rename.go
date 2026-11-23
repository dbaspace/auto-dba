package cdc

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	rlNameRE       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	rlCreateHeadRE = regexp.MustCompile("(?is)^\\s*CREATE\\s+ROUTINE\\s+LOAD\\s+\\S+\\s+ON\\s+")
	rlKafkaHeadRE  = regexp.MustCompile(`(?is)FROM\s+KAFKA\s*\(`)
	rlPairRE       = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"\s*=\s*"((?:[^"\\]|\\.)*)"`)
)

// ValidRoutineLoadName 作业名只允许字母、数字、下划线，不能以数字开头。
func ValidRoutineLoadName(name string) bool {
	return rlNameRE.MatchString(strings.TrimSpace(name))
}

// ParseRLProgress 解析 SHOW ROUTINE LOAD 的 Progress（各分区已消费位点），返回新作业起始位点（已消费位点 + 1）。
func ParseRLProgress(raw string) (partitions, offsets []string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil, fmt.Errorf("Progress 为空，无法确定消费位点")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, nil, fmt.Errorf("Progress 不是 JSON：%s", raw)
	}
	type pv struct {
		id  int
		key string
		off string
	}
	var list []pv
	for k, v := range m {
		id, perr := strconv.Atoi(strings.TrimSpace(k))
		if perr != nil {
			return nil, nil, fmt.Errorf("Progress 分区号无效：%s", k)
		}
		val := strings.TrimSpace(fmt.Sprint(v))
		var off string
		switch strings.ToUpper(val) {
		case "OFFSET_BEGINNING", "OFFSET_END":
			off = strings.ToUpper(val)
		case "OFFSET_ZERO":
			off = "0"
		default:
			n, nerr := strconv.ParseInt(val, 10, 64)
			if nerr != nil {
				return nil, nil, fmt.Errorf("分区 %s 的位点无法识别：%s", k, val)
			}
			off = strconv.FormatInt(n+1, 10)
		}
		list = append(list, pv{id: id, key: strconv.Itoa(id), off: off})
	}
	if len(list) == 0 {
		return nil, nil, fmt.Errorf("Progress 没有分区，无法确定消费位点")
	}
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
	for _, p := range list {
		partitions = append(partitions, p.key)
		offsets = append(offsets, p.off)
	}
	return partitions, offsets, nil
}

// ShowCreateRoutineLoad 读作业的建作业语句。
func ShowCreateRoutineLoad(ctx context.Context, db *sql.DB, targetDB, name string) (string, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SHOW CREATE ROUTINE LOAD `%s`.`%s`", targetDB, name))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return "", err
		}
		for _, v := range vals {
			if s := asString(v); rlCreateHeadRE.MatchString(s) {
				return s, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("未读到作业 %s 的建作业语句", name)
}

// BuildRenamedRoutineLoadSQL 把原建作业语句换成新名字，并从指定分区位点开始消费。
func BuildRenamedRoutineLoadSQL(createSQL, targetDB, newName string, partitions, offsets []string) (string, error) {
	src := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(createSQL), ";"))
	head := rlCreateHeadRE.FindStringIndex(src)
	if head == nil {
		return "", fmt.Errorf("无法识别建作业语句开头")
	}
	if len(partitions) == 0 || len(partitions) != len(offsets) {
		return "", fmt.Errorf("分区位点为空")
	}
	body := src[head[1]:]
	locs := rlKafkaHeadRE.FindAllStringIndex(body, -1)
	if len(locs) == 0 {
		return "", fmt.Errorf("建作业语句里没有 FROM KAFKA")
	}
	loc := locs[len(locs)-1]
	end := strings.LastIndex(body, ")")
	if end < loc[1] {
		return "", fmt.Errorf("FROM KAFKA 括号不完整")
	}
	var pairs []string
	for _, m := range rlPairRE.FindAllStringSubmatch(body[loc[1]:end], -1) {
		switch strings.ToLower(m[1]) {
		case "kafka_partitions", "kafka_offsets", "property.kafka_default_offsets":
			continue
		}
		pairs = append(pairs, fmt.Sprintf(`"%s" = "%s"`, m[1], m[2]))
		if strings.EqualFold(m[1], "kafka_topic") {
			pairs = append(pairs,
				fmt.Sprintf(`"kafka_partitions" = "%s"`, strings.Join(partitions, ",")),
				fmt.Sprintf(`"kafka_offsets" = "%s"`, strings.Join(offsets, ",")))
		}
	}
	if !strings.Contains(strings.Join(pairs, ","), `"kafka_partitions"`) {
		return "", fmt.Errorf("建作业语句里没有 kafka_topic")
	}
	return fmt.Sprintf("CREATE ROUTINE LOAD `%s`.`%s` ON %s FROM KAFKA (\n  %s\n);",
		targetDB, newName, normalizeRLOnClause(body[:loc[0]]), strings.Join(pairs, ",\n  ")), nil
}

// normalizeRLOnClause SHOW CREATE 在表名后多输出一个逗号（"ON t1,\nCOLUMNS ..."），原样执行会报语法错误。
func normalizeRLOnClause(s string) string {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == '\r' })
	if i < 0 {
		return s
	}
	table, rest := s[:i], strings.TrimSpace(s[i:])
	rest = strings.TrimSpace(strings.TrimPrefix(rest, ","))
	if rest == "" {
		return table
	}
	return table + "\n" + rest
}

// RecreateResult 重建作业的结果。
type RecreateResult struct {
	CreateSQL  string
	Partitions []string
	Offsets    []string
	Warnings   []string
}

// RecreateRoutineLoad 暂停旧作业、按暂停后的位点用新名字创建、再停止旧作业。
// 返回错误时旧作业已恢复到原来的状态；原来是暂停的，新作业也保持暂停。
func RecreateRoutineLoad(ctx context.Context, db *sql.DB, targetDB, oldName, oldState, showCreate, newName string, logf func(level, msg string)) (*RecreateResult, error) {
	if logf == nil {
		logf = func(string, string) {}
	}
	q := func(n string) string { return fmt.Sprintf("`%s`.`%s`", targetDB, n) }
	exec := func(stmt string) error {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			logf("WARN", stmt+" 失败: "+err.Error())
			return err
		}
		logf("INFO", stmt)
		return nil
	}
	wasPaused := strings.EqualFold(strings.TrimSpace(oldState), "PAUSED")
	if !wasPaused {
		if err := exec("PAUSE ROUTINE LOAD FOR " + q(oldName)); err != nil {
			return nil, fmt.Errorf("暂停旧作业失败: %w", err)
		}
	}
	fail := func(reason string) error {
		if !wasPaused {
			_ = exec("RESUME ROUTINE LOAD FOR " + q(oldName))
		}
		return fmt.Errorf("%s，已恢复旧作业", reason)
	}
	job, err := waitRoutineLoadPaused(ctx, db, targetDB, oldName)
	if err != nil {
		return nil, fail("暂停后读取位点失败: " + err.Error())
	}
	parts, offs, err := ParseRLProgress(job.Progress)
	if err != nil {
		return nil, fail(err.Error())
	}
	createSQL, err := BuildRenamedRoutineLoadSQL(showCreate, targetDB, newName, parts, offs)
	if err != nil {
		return nil, fail("生成新建作业语句失败: " + err.Error())
	}
	logf("INFO", fmt.Sprintf("旧作业 %s 位点：分区 %s，新作业起始位点 %s", oldName, strings.Join(parts, ","), strings.Join(offs, ",")))
	if err := exec(createSQL); err != nil {
		return nil, fail("创建新作业失败: " + err.Error())
	}
	res := &RecreateResult{CreateSQL: createSQL, Partitions: parts, Offsets: offs}
	if wasPaused {
		if err := exec("PAUSE ROUTINE LOAD FOR " + q(newName)); err != nil {
			res.Warnings = append(res.Warnings, "新作业暂停失败: "+err.Error())
		}
	}
	if err := exec("STOP ROUTINE LOAD FOR " + q(oldName)); err != nil {
		res.Warnings = append(res.Warnings, "停止旧作业失败，请手动执行 STOP ROUTINE LOAD FOR "+q(oldName)+": "+err.Error())
	}
	return res, nil
}

// waitRoutineLoadPaused 等作业进入 PAUSED 且位点连续两次不变，再返回最终位点。
func waitRoutineLoadPaused(ctx context.Context, db *sql.DB, targetDB, name string) (TargetRoutineLoad, error) {
	var last TargetRoutineLoad
	for i := 0; i < 20; i++ {
		jobs, err := ListTargetRoutineLoads(ctx, db, targetDB)
		if err != nil {
			return last, err
		}
		job, ok := FindRoutineLoad(jobs, name)
		if !ok {
			return last, fmt.Errorf("作业 %s 不存在", name)
		}
		if strings.EqualFold(job.State, "PAUSED") && i > 0 && job.Progress == last.Progress {
			return job, nil
		}
		last = job
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if !strings.EqualFold(last.State, "PAUSED") {
		return last, fmt.Errorf("作业 %s 未进入 PAUSED（当前 %s）", name, last.State)
	}
	return last, nil
}

// FindRoutineLoad 在作业列表里按名字找，同名时优先未停止的。
func FindRoutineLoad(jobs []TargetRoutineLoad, name string) (TargetRoutineLoad, bool) {
	return findRLJob(jobs, name, false)
}

// SetRoutineLoadBinding 写目标表的绑定名：有对应映射时写映射的 routine_load_name，否则写 extra.routine_load_names。
// name 为空表示解除绑定。返回要写回 extra 的字段。
func SetRoutineLoadBinding(extra map[string]string, target, name string) (map[string]string, error) {
	target, name = strings.TrimSpace(target), strings.TrimSpace(name)
	fields := map[string]string{}
	inMapping := false
	if raw := strings.TrimSpace(extra["mappings"]); raw != "" {
		var maps []map[string]any
		if err := json.Unmarshal([]byte(raw), &maps); err != nil {
			return nil, fmt.Errorf("解析映射失败: %w", err)
		}
		changed := false
		for _, m := range maps {
			if !strings.EqualFold(strings.TrimSpace(fmt.Sprint(m["target_table"])), target) {
				continue
			}
			if st := strings.TrimSpace(fmt.Sprint(m["status"])); strings.EqualFold(st, "deleted") {
				continue
			}
			inMapping = true
			if name == "" {
				if _, ok := m["routine_load_name"]; ok {
					delete(m, "routine_load_name")
					changed = true
				}
			} else if fmt.Sprint(m["routine_load_name"]) != name {
				m["routine_load_name"] = name
				changed = true
			}
		}
		if changed {
			b, _ := json.Marshal(maps)
			fields["mappings"] = string(b)
		}
	}
	names := map[string]string{}
	_ = json.Unmarshal([]byte(strings.TrimSpace(extra["routine_load_names"])), &names)
	for k := range names {
		if strings.EqualFold(k, target) {
			delete(names, k)
		}
	}
	if name != "" && !inMapping {
		names[target] = name
	}
	if len(names) == 0 {
		if strings.TrimSpace(extra["routine_load_names"]) != "" {
			fields["routine_load_names"] = ""
		}
	} else {
		b, _ := json.Marshal(names)
		fields["routine_load_names"] = string(b)
	}
	return fields, nil
}
