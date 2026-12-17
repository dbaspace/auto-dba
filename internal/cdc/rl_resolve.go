package cdc

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"auto-dba/internal/store"
)

// Routine Load 名字的来源。
const (
	RLSourceBound      = "bound"
	RLSourceDerived    = "derived"
	RLSourceDiscovered = "discovered"
	RLSourceAmbiguous  = "ambiguous"
	RLSourceMissing    = "missing"
)

// TargetRoutineLoad 目标库 SHOW ALL ROUTINE LOAD 的一行。
type TargetRoutineLoad struct {
	JobID     string   `json:"-"`
	Statistic string   `json:"-"`
	Name      string   `json:"name"`
	Table     string   `json:"table"`
	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	Topics    []string `json:"topics,omitempty"`
	Progress  string   `json:"progress,omitempty"`
}

// RoutineLoadSpec 解析一个任务 Routine Load 名字所需的参数。
type RoutineLoadSpec struct {
	TaskType    string
	Env         string
	SourceDB    string
	TopicPrefix string
	ShardMerged bool
	// Bindings 小写目标表 -> 绑定的作业名。
	Bindings map[string]string
	// Topics 小写目标表 -> 本任务给该表写入的 topic，多个同表作业时用来挑选。
	Topics map[string][]string
}

func rlFinalState(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "STOPPED", "CANCELLED":
		return true
	}
	return false
}

// RoutineLoadActive 作业仍存在且可暂停/恢复。
func RoutineLoadActive(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "RUNNING", "NEED_SCHEDULE", "PAUSED":
		return true
	}
	return false
}

// ListTargetRoutineLoads 一次取出目标库全部 Routine Load（含已停止的）。
func ListTargetRoutineLoads(ctx context.Context, db *sql.DB, targetDB string) ([]TargetRoutineLoad, error) {
	if db == nil {
		return nil, fmt.Errorf("目标端未连接")
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SHOW ALL ROUTINE LOAD FROM `%s`", strings.ReplaceAll(targetDB, "`", "``")))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	idx := func(name string) int { return indexFold(cols, name) }
	nameI, tableI, stateI := idx("Name"), idx("TableName"), idx("State")
	reasonI, dsI, progI := idx("ReasonOfStateChanged"), idx("DataSourceProperties"), idx("Progress")
	if nameI < 0 {
		return nil, fmt.Errorf("SHOW ALL ROUTINE LOAD 结果缺少 Name 列")
	}
	var out []TargetRoutineLoad
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		col := func(i int) string {
			if i < 0 {
				return ""
			}
			return asString(vals[i])
		}
		out = append(out, TargetRoutineLoad{
			JobID: col(idx("Id")), Statistic: col(idx("Statistic")), Name: col(nameI),
			Table:    col(tableI),
			State:    strings.ToUpper(col(stateI)),
			Reason:   col(reasonI),
			Topics:   parseRLTopics(col(dsI)),
			Progress: col(progI),
		})
	}
	return out, rows.Err()
}

func parseRLTopics(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return nil
	}
	var out []string
	for k, v := range obj {
		if !strings.EqualFold(k, "topic") && !strings.EqualFold(k, "kafka_topic") {
			continue
		}
		for _, t := range strings.Split(fmt.Sprint(v), ",") {
			if t = strings.TrimSpace(t); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

// ParseRoutineLoadBindings 读 extra.routine_load_names（目标表 -> 作业名的 JSON）和映射里的 routine_load_name。
func ParseRoutineLoadBindings(extra map[string]string) map[string]string {
	out := map[string]string{}
	if extra == nil {
		return out
	}
	var m map[string]string
	if json.Unmarshal([]byte(strings.TrimSpace(extra["routine_load_names"])), &m) == nil {
		for k, v := range m {
			if k, v = strings.TrimSpace(k), strings.TrimSpace(v); k != "" && v != "" {
				out[strings.ToLower(k)] = v
			}
		}
	}
	for _, mp := range ParseMappingsJSON(extra["mappings"]) {
		if strings.EqualFold(mp.Status, "deleted") {
			continue
		}
		k, v := strings.ToLower(strings.TrimSpace(mp.TargetTable)), strings.TrimSpace(mp.RoutineLoadName)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

// NewRoutineLoadSpec 按任务参数组装；more 是根任务等上级的 extra，绑定名在本任务未设置时继承。
func NewRoutineLoadSpec(t *store.CDCTask, extra map[string]string, more ...map[string]string) RoutineLoadSpec {
	spec := RoutineLoadSpec{Bindings: map[string]string{}, Topics: map[string][]string{}}
	if t != nil {
		spec.TaskType = t.TaskType
		spec.SourceDB = t.SourceDB
	}
	pick := func(key string) string {
		if v := strings.TrimSpace(extra[key]); v != "" {
			return v
		}
		for _, m := range more {
			if v := strings.TrimSpace(m[key]); v != "" {
				return v
			}
		}
		return ""
	}
	spec.Env = pick("env")
	spec.TopicPrefix = pick("topic_prefix")
	spec.ShardMerged = ShardMergedRL(extra)
	schema := defaultStr(pick("source_schema"), "public")
	all := append([]map[string]string{extra}, more...)
	for i := len(all) - 1; i >= 0; i-- {
		for k, v := range ParseRoutineLoadBindings(all[i]) {
			spec.Bindings[k] = v
		}
	}
	for _, m := range ParseMappingsJSON(extra["mappings"]) {
		k := strings.ToLower(strings.TrimSpace(m.TargetTable))
		if k == "" {
			continue
		}
		topics := m.KafkaTopics
		if len(topics) == 0 {
			topics = CollectMappingKafkaTopics(spec.TopicPrefix, schema, m)
		}
		spec.Topics[k] = append(spec.Topics[k], topics...)
	}
	for _, tb := range splitCSV(extra["tables"]) {
		k := strings.ToLower(tb)
		if _, ok := spec.Topics[k]; !ok {
			if topic := BuildKafkaTopicName(spec.TopicPrefix, schema, tb); topic != "" {
				spec.Topics[k] = []string{topic}
			}
		}
	}
	return spec
}

// TaskRoutineLoadSpec 本任务参数加上根任务的绑定名。
func TaskRoutineLoadSpec(st *store.DB, t *store.CDCTask, extra map[string]string) RoutineLoadSpec {
	var more []map[string]string
	if st != nil && t != nil {
		if id := VersionTaskID(t); id != "" && id != t.ID {
			if root, err := st.GetCDC(id); err == nil && root != nil {
				more = append(more, parseTaskExtra(root.Description))
			}
		}
	}
	return NewRoutineLoadSpec(t, extra, more...)
}

func (s RoutineLoadSpec) probeNames(table string) []string {
	return routineLoadProbeNames(s.TaskType, s.Env, s.SourceDB, s.TopicPrefix, table, s.ShardMerged)
}

// DerivedName 按命名规则算出的现行名。
func (s RoutineLoadSpec) DerivedName(table string) string {
	return s.probeNames(table)[0]
}

// ResolveTaskRoutineLoads 每张目标表的作业名和状态：绑定名、规则名、按目标表和 topic 自动识别。
func ResolveTaskRoutineLoads(ctx context.Context, db *sql.DB, targetDB string, spec RoutineLoadSpec, targets []string) []PipelineRoutineLoad {
	out := make([]PipelineRoutineLoad, 0, len(targets))
	if db == nil {
		return out
	}
	jobs, err := ListTargetRoutineLoads(ctx, db, targetDB)
	if err != nil {
		return resolveRoutineLoadsByProbe(ctx, db, targetDB, spec, targets, err)
	}
	for _, table := range targets {
		out = append(out, ResolveRoutineLoadFromJobs(jobs, spec, table))
	}
	return out
}

// ResolveRoutineLoadFromJobs 在已取出的作业列表里解析一张目标表。
func ResolveRoutineLoadFromJobs(jobs []TargetRoutineLoad, spec RoutineLoadSpec, table string) PipelineRoutineLoad {
	table = strings.TrimSpace(table)
	key := strings.ToLower(table)
	names := spec.probeNames(table)
	item := PipelineRoutineLoad{Name: names[0], Table: table, State: "NOT_FOUND", Source: RLSourceMissing, Bound: strings.TrimSpace(spec.Bindings[key])}
	use := func(j TargetRoutineLoad, source string) PipelineRoutineLoad {
		item.Name, item.State, item.Source = j.Name, defaultStr(j.State, "UNKNOWN"), source
		item.Reason = joinReason(j.Reason, item.Reason)
		return item
	}

	if bound := strings.TrimSpace(spec.Bindings[key]); bound != "" {
		if j, ok := findRLJob(jobs, bound, true); ok {
			return use(j, RLSourceBound)
		}
		if j, ok := findRLJob(jobs, bound, false); ok {
			item.Name, item.State, item.Source = j.Name, j.State, RLSourceBound
			item.Reason = joinReason(fmt.Sprintf("绑定的作业 %s 已 %s", j.Name, j.State), j.Reason)
			return item
		}
		item.Reason = fmt.Sprintf("绑定的作业 %s 不存在", bound)
		item.Name, item.Source = bound, RLSourceBound
	}

	for _, n := range names {
		if j, ok := findRLJob(jobs, n, true); ok {
			return use(j, RLSourceDerived)
		}
	}

	var same []TargetRoutineLoad
	var stopped []TargetRoutineLoad
	for _, j := range jobs {
		if !strings.EqualFold(strings.TrimSpace(j.Table), table) {
			continue
		}
		if rlFinalState(j.State) {
			stopped = append(stopped, j)
			continue
		}
		same = append(same, j)
	}
	if len(same) > 1 {
		if want := spec.Topics[key]; len(want) > 0 {
			var hit []TargetRoutineLoad
			for _, j := range same {
				if topicsOverlap(j.Topics, want) {
					hit = append(hit, j)
				}
			}
			if len(hit) > 0 {
				same = hit
			}
		}
	}
	if len(same) > 1 {
		var running []TargetRoutineLoad
		for _, j := range same {
			if !strings.EqualFold(j.State, "PAUSED") {
				running = append(running, j)
			}
		}
		if len(running) == 1 {
			same = running
		}
	}
	switch {
	case len(same) == 1:
		return use(same[0], RLSourceDiscovered)
	case len(same) > 1:
		cands := make([]string, 0, len(same))
		for _, j := range same {
			cands = append(cands, j.Name)
		}
		sort.Strings(cands)
		item.State, item.Source, item.Candidates = "UNKNOWN", RLSourceAmbiguous, cands
		item.Reason = joinReason(item.Reason, fmt.Sprintf("目标表上有 %d 个作业（%s），请手工绑定", len(cands), strings.Join(cands, "、")))
		return item
	}
	if item.Source == RLSourceBound {
		return item
	}
	if len(stopped) > 0 {
		names := make([]string, 0, len(stopped))
		for _, j := range stopped {
			names = append(names, j.Name+"("+j.State+")")
		}
		sort.Strings(names)
		item.Reason = joinReason(item.Reason, "目标表只有已停止的作业："+strings.Join(names, "、"))
	}
	return item
}

// findRLJob 按名字找作业；active=true 只找未停止的，同名时优先未停止的。
func findRLJob(jobs []TargetRoutineLoad, name string, active bool) (TargetRoutineLoad, bool) {
	var hit *TargetRoutineLoad
	for i := range jobs {
		j := &jobs[i]
		if !strings.EqualFold(j.Name, name) {
			continue
		}
		final := rlFinalState(j.State)
		if active && final {
			continue
		}
		if hit == nil || (rlFinalState(hit.State) && !final) {
			hit = j
		}
	}
	if hit == nil {
		return TargetRoutineLoad{}, false
	}
	return *hit, true
}

func topicsOverlap(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(y)) {
				return true
			}
		}
	}
	return false
}

func joinReason(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "；")
}

// resolveRoutineLoadsByProbe SHOW ALL 不可用时逐个按名字查（原有方式），并带回失败原因。
func resolveRoutineLoadsByProbe(ctx context.Context, db *sql.DB, targetDB string, spec RoutineLoadSpec, targets []string, listErr error) []PipelineRoutineLoad {
	out := make([]PipelineRoutineLoad, 0, len(targets))
	for _, table := range targets {
		names := spec.probeNames(table)
		source := RLSourceDerived
		if bound := strings.TrimSpace(spec.Bindings[strings.ToLower(strings.TrimSpace(table))]); bound != "" {
			names = append([]string{bound}, names...)
			source = RLSourceBound
		}
		item := PipelineRoutineLoad{Name: names[0], Table: table, State: "UNKNOWN", Source: source}
		if source == RLSourceBound {
			item.Bound = names[0]
		}
		for i, name := range names {
			state, reason, found, missing, err := lookupRoutineLoad(ctx, db, targetDB, name)
			if err != nil {
				item.Name = name
				item.Reason = joinReason(err.Error(), "SHOW ALL ROUTINE LOAD 失败："+listErr.Error())
				break
			}
			if found {
				item.Name = name
				if state != "" {
					item.State = state
				}
				item.Reason = reason
				if i > 0 && source == RLSourceBound {
					item.Source = RLSourceDerived
				}
				break
			}
			if !missing {
				break
			}
			if i == len(names)-1 {
				item.Name = names[0]
				item.State = "NOT_FOUND"
				item.Source = RLSourceMissing
				if source == RLSourceBound {
					item.Source = RLSourceBound
					item.Reason = fmt.Sprintf("绑定的作业 %s 不存在", names[0])
				}
			}
		}
		out = append(out, item)
	}
	return out
}

// ResolveRoutineLoadNames 解析出要操作的作业名；找不到时用绑定名或规则名，保持原来的行为。
func ResolveRoutineLoadNames(rls []PipelineRoutineLoad) map[string]string {
	out := map[string]string{}
	for _, rl := range rls {
		if strings.TrimSpace(rl.Name) == "" {
			continue
		}
		out[strings.ToLower(rl.Table)] = rl.Name
	}
	return out
}
