package cdc

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// AlterRLInput 一个父任务重建 Routine Load 所需的链路参数。
type AlterRLInput struct {
	ParentID     string
	SourceDB     string
	Env          string
	TopicPrefix  string
	Schema       string
	Brokers      string
	Mode         string
	SchemaMode   string
	SchemaSource string
	Conc         int
	SourceTables []string
	// BoundName 平台为该目标表绑定的作业名，优先于规则名。
	BoundName string
}

// AlterRLPlan 解析后的一个 Routine Load。多个分库解析到同一个名字时合并为一个，topic 取并集。
type AlterRLPlan struct {
	Name         string            `json:"name"`
	ParentID     string            `json:"parent_id"`
	ParentIDs    []string          `json:"parent_ids,omitempty"`
	SourceDB     string            `json:"source_db"`
	SourceDBs    []string          `json:"source_dbs,omitempty"`
	Topics       []string          `json:"topics,omitempty"`
	Found        bool              `json:"found"`
	PauseSQL     string            `json:"pause_sql"`
	StopSQL      string            `json:"stop_sql"`
	CreateSQL    string            `json:"create_sql"`
	AlterSQL     string            `json:"alter_sql,omitempty"`
	ResumeSQL    string            `json:"resume_sql,omitempty"`
	Format       TaskMessageFormat `json:"format,omitempty"`
	AddedColumns []string          `json:"added_columns,omitempty"`
	protected    alterProtected
	Problem      string            `json:"problem,omitempty"`
	job          TargetRoutineLoad `json:"-"`
	before       string
	after        string
	brokers      string
}

func (in AlterRLInput) topic() string {
	prefix := strings.TrimSpace(in.TopicPrefix)
	if prefix == "" || len(in.SourceTables) == 0 {
		return ""
	}
	schema := defaultStr(strings.TrimSpace(in.Schema), "public")
	return prefix + "." + schema + "." + strings.TrimSpace(in.SourceTables[0])
}

// ResolveRoutineLoadName 按目标端实际存在的名字解析：先现行名，再早期 rl_表名。
// 都不存在时返回现行名；db 为空或查询失败时返回现行名并带上错误。
func ResolveRoutineLoadName(ctx context.Context, db *sql.DB, targetDB, env, sourceDB, topicPrefix, table string) (name string, found bool, err error) {
	names := routineLoadProbeNames("alter_schema", env, sourceDB, topicPrefix, table, false)
	if db == nil {
		return names[0], false, nil
	}
	for _, n := range names {
		_, _, ok, _, lerr := lookupRoutineLoad(ctx, db, targetDB, n)
		if lerr != nil {
			return names[0], false, lerr
		}
		if ok {
			return n, true, nil
		}
	}
	return names[0], false, nil
}

// PlanAlterRoutineLoads 为补字段后的目标表规划各分库的 Routine Load：按实际名字解析、同名合并。
func PlanAlterRoutineLoads(ctx context.Context, db *sql.DB, targetDB, table string, existingCols []string, addCols []SchemaDiffColumn, offset string, inputs []AlterRLInput) ([]AlterRLPlan, []string) {
	var plans []AlterRLPlan
	var warns []string
	byName := map[string]int{}
	membersByName := map[string][]AlterRLInput{}
	var jobs []TargetRoutineLoad
	var listErr error
	if db != nil {
		jobs, listErr = ListTargetRoutineLoads(ctx, db, targetDB)
	}
	for _, in := range inputs {
		var name string
		var found bool
		var err error
		if db != nil && listErr == nil {
			spec := RoutineLoadSpec{TaskType: "alter_schema", Env: in.Env, SourceDB: in.SourceDB, TopicPrefix: in.TopicPrefix}
			key := strings.ToLower(strings.TrimSpace(table))
			if b := strings.TrimSpace(in.BoundName); b != "" {
				spec.Bindings = map[string]string{key: b}
			}
			if topic := in.topic(); topic != "" {
				spec.Topics = map[string][]string{key: {topic}}
			}
			rl := ResolveRoutineLoadFromJobs(jobs, spec, table)
			name, found = rl.Name, RoutineLoadActive(rl.State)
			if rl.Source == RLSourceAmbiguous {
				warns = append(warns, fmt.Sprintf("%s：%s", table, rl.Reason))
			}
		} else if b := strings.TrimSpace(in.BoundName); b != "" {
			name = b
			if db != nil {
				_, _, found, _, err = lookupRoutineLoad(ctx, db, targetDB, b)
			}
		} else {
			name, found, err = ResolveRoutineLoadName(ctx, db, targetDB, in.Env, in.SourceDB, in.TopicPrefix, table)
		}
		if err != nil {
			warns = append(warns, fmt.Sprintf("未能核对目标端 Routine Load 实际名称（%s）：%s", name, err.Error()))
		}
		key := strings.ToLower(name)
		topic := in.topic()
		if i, ok := byName[key]; ok {
			p := &plans[i]
			p.ParentIDs = append(p.ParentIDs, in.ParentID)
			p.SourceDBs = append(p.SourceDBs, in.SourceDB)
			membersByName[key] = append(membersByName[key], in)
			if topic != "" && !containsFold(p.Topics, topic) {
				p.Topics = append(p.Topics, topic)
			}
			continue
		}
		byName[key] = len(plans)
		membersByName[key] = append(membersByName[key], in)
		p := AlterRLPlan{
			Name: name, ParentID: in.ParentID, ParentIDs: []string{in.ParentID},
			SourceDB: in.SourceDB, SourceDBs: []string{in.SourceDB}, Found: found,
			brokers: in.Brokers,
		}
		if topic != "" {
			p.Topics = []string{topic}
		}
		plans = append(plans, p)
	}
	for i := range plans {
		p := &plans[i]
		members := membersByName[strings.ToLower(p.Name)]
		if len(p.ParentIDs) > 1 {
			warns = append(warns, fmt.Sprintf("%s 被 %d 个分库共用，原地更新时合并消费 %d 个 topic", p.Name, len(p.ParentIDs), len(p.Topics)))
		}
		if db == nil || listErr != nil {
			p.Problem = "未核实目标端作业"
			continue
		}
		if err := p.prepare(ctx, db, targetDB, table, jobs, members, addCols); err != nil {
			p.Problem = err.Error()
		}
	}
	for _, c := range selectedAlterColumns(addCols) {
		if c.NotNull {
			warns = append(warns, fmt.Sprintf("新列 %s 为 NOT NULL：消息里缺该字段的行会被 Routine Load 当作错误行过滤", c.Name))
		}
	}
	return plans, warns
}

// AlterCheckSQL 手动执行时确认加列完成的语句。
func AlterCheckSQL(targetDB, table string) string {
	return fmt.Sprintf("SHOW ALTER TABLE COLUMN FROM `%s` WHERE TableName = '%s' ORDER BY CreateTime DESC LIMIT 1;", targetDB, strings.ReplaceAll(table, "'", "''"))
}

func alterRLCreateSQL(targetDB, table, rl, brokers string, topics []string, mode string, existingCols []string, addCols []SchemaDiffColumn, conc int, offset, schemaMode string) string {
	if conc <= 0 {
		conc = 3
	}
	all := append([]string{}, existingCols...)
	seen := map[string]struct{}{}
	for _, c := range all {
		seen[strings.ToLower(c)] = struct{}{}
	}
	for _, c := range selectedAlterColumns(addCols) {
		if _, ok := seen[strings.ToLower(c.Name)]; ok {
			continue
		}
		all = append(all, c.Name)
	}
	var keys []string
	for _, c := range all {
		if IsSRMetaColumn(c) {
			continue
		}
		keys = append(keys, c)
	}
	if len(keys) == 0 || len(topics) == 0 {
		return ""
	}
	return buildRoutineLoadSQL(targetDB, table, rl, keys, conc, brokers, topics, mode, NormalizeKafkaOffset(offset), schemaMode)
}
