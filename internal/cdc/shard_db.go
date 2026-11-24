package cdc

import (
	"encoding/json"
	"fmt"
	"strings"
)

type ShardDbBinding struct {
	DbName          string `json:"db_name"`
	PublicationName string `json:"publication_name"`
	SlotName        string `json:"slot_name"`
	ConnectorName   string `json:"connector_name"`
}

func ShardModeActive(extra map[string]string) bool {
	if extra == nil {
		return false
	}
	if extra["shard_db"] != "true" && extra["source_scope_mode"] != "multi_db" {
		return false
	}
	return len(ResolveShardDBs(extra, "")) >= 2
}

func ResolveShardDBs(extra map[string]string, representative string) []string {
	if extra == nil {
		if representative != "" {
			return []string{representative}
		}
		return nil
	}
	names := splitCSV(extra["source_db_names"])
	rep := strings.TrimSpace(representative)
	if rep == "" {
		rep = strings.TrimSpace(extra["representative_db"])
	}
	if extra["shard_db"] != "true" && extra["source_scope_mode"] != "multi_db" {
		if rep != "" {
			return []string{rep}
		}
		if len(names) == 1 {
			return names
		}
		return nil
	}
	if len(names) < 2 {
		if rep != "" {
			return []string{rep}
		}
		return names
	}
	if rep != "" && !containsFold(names, rep) {
		names = append([]string{rep}, names...)
	}
	return cleanStringSlice(names)
}

// MatchNumericShardName 分库名须以前缀开头，且去掉可选一个分隔 `_` 后后缀为非空纯数字。
// 例：prefix=db_order_ / db_order 匹配 db_order_0；拒绝 db_ordering_config。
func MatchNumericShardName(name, prefix string) bool {
	name = strings.TrimSpace(name)
	prefix = strings.TrimSpace(prefix)
	if name == "" || prefix == "" {
		return false
	}
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	rest := name[len(prefix):]
	if strings.HasPrefix(rest, "_") {
		rest = rest[1:]
	}
	if rest == "" {
		return false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// FilterNumericShardNames 按 MatchNumericShardName 过滤库名列表。
func FilterNumericShardNames(names []string, prefix string) []string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return nil
	}
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if MatchNumericShardName(n, prefix) {
			out = append(out, n)
		}
	}
	return out
}

func ValidateShardCreate(extra map[string]string, sourceDB string) error {
	if extra == nil {
		return nil
	}
	if extra["shard_db"] != "true" && extra["source_scope_mode"] != "multi_db" {
		return nil
	}
	dbs := ResolveShardDBs(extra, sourceDB)
	if len(dbs) < 2 {
		return fmt.Errorf("多分库至少需要匹配 2 个库")
	}
	rep := strings.TrimSpace(sourceDB)
	if rep == "" {
		return fmt.Errorf("多分库时代表库必填")
	}
	if !containsFold(dbs, rep) {
		return fmt.Errorf("代表库 %q 必须包含在 source_db_names 中", rep)
	}
	if prefix := strings.TrimSpace(extra["source_db_prefix"]); prefix != "" {
		for _, db := range dbs {
			if !MatchNumericShardName(db, prefix) {
				return fmt.Errorf("分库 %q 不匹配前缀且后缀为数字的规则 %q", db, prefix)
			}
		}
	}
	return nil
}

func BuildShardBindings(extra map[string]string, representative, pub, slot, connector string) []ShardDbBinding {
	dbs := ResolveShardDBs(extra, representative)
	if len(dbs) == 0 && representative != "" {
		dbs = []string{representative}
	}
	out := make([]ShardDbBinding, 0, len(dbs))
	rep := strings.TrimSpace(representative)
	env := ""
	if extra != nil {
		env = extra["env"]
	}
	for _, db := range dbs {
		if strings.EqualFold(db, rep) || len(out) == 0 && rep == "" {
			out = append(out, ShardDbBinding{
				DbName:          db,
				PublicationName: defaultStr(pub, generatePublicationName(env, db)),
				SlotName:        defaultStr(slot, generateSlotName(env, db)),
				ConnectorName:   defaultStr(connector, generateConnectorName(env, db)),
			})
			continue
		}
		out = append(out, ShardDbBinding{
			DbName:          db,
			PublicationName: generatePublicationName(env, db),
			SlotName:        generateSlotName(env, db),
			ConnectorName:   generateConnectorName(env, db),
		})
	}
	return out
}

func ParseShardBindings(extra map[string]string) []ShardDbBinding {
	if extra == nil {
		return nil
	}
	raw := strings.TrimSpace(extra["shard_db_bindings"])
	if raw == "" || raw == "null" {
		return nil
	}
	var out []ShardDbBinding
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func PersistShardBindings(extra map[string]string, bindings []ShardDbBinding) {
	if extra == nil {
		return
	}
	if len(bindings) == 0 {
		delete(extra, "shard_db_bindings")
		return
	}
	b, err := json.Marshal(bindings)
	if err != nil {
		return
	}
	extra["shard_db_bindings"] = string(b)
	if len(bindings) >= 2 {
		extra["shard_db"] = "true"
		extra["source_scope_mode"] = "multi_db"
		names := make([]string, 0, len(bindings))
		for _, x := range bindings {
			names = append(names, x.DbName)
		}
		extra["source_db_names"] = strings.Join(names, ",")
	}
}

func ResolveOrBuildShardBindings(extra map[string]string, representative, pub, slot, connector string) []ShardDbBinding {
	if existing := ParseShardBindings(extra); len(existing) > 0 {
		return existing
	}
	return BuildShardBindings(extra, representative, pub, slot, connector)
}

func containsFold(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

func MappingAppliesToDB(m TableMapping, db string) bool {
	names := cleanStringSlice(m.SourceDbNames)
	if len(names) == 0 || !strings.EqualFold(strings.TrimSpace(m.SourceDbScope), "explicit") {
		return true
	}
	return containsFold(names, db)
}

// ResolveMappingSourceTables 计算一条映射在某个物理库里要保留的源表。
// 有 shard_pattern 时用该库实际表名重匹配；匹配为空则回退显式 source_tables。
// 没有 pattern 的单表始终保留显式表名。不把库里其他未提交的表加进来。
func ResolveMappingSourceTables(live []string, m TableMapping) []string {
	explicit := cleanStringSlice(m.SourceTables)
	if len(explicit) == 0 && strings.TrimSpace(m.TargetTable) != "" {
		explicit = []string{strings.TrimSpace(m.TargetTable)}
	}
	pattern := strings.TrimSpace(m.ShardPattern)
	if pattern == "" {
		return explicit
	}
	matched, err := FilterTablesByPattern(live, pattern, "")
	if err != nil || len(matched) == 0 {
		return explicit
	}
	if len(cleanStringSlice(m.SourceTables)) == 0 {
		return matched
	}
	hit := intersectFold(matched, explicit)
	if len(hit) == 0 {
		return explicit
	}
	return hit
}

// mappingsScopedToDB 只保留库范围覆盖该物理库的映射，不改 source_tables。
func mappingsScopedToDB(maps []TableMapping, db string) []TableMapping {
	var out []TableMapping
	for _, m := range maps {
		if MappingAppliesToDB(m, db) {
			out = append(out, m)
		}
	}
	return out
}

// resolveSubmittedForDB 计算某个物理库这次工单要使用的映射和源表。
// liveOK 时与 publication 相同：pattern 在该库重匹配，匹配为空回退显式表名，单表保留显式表名。
// 连不上或解析为空时，回退为按库范围切开的已保存 source_tables。
func resolveSubmittedForDB(live []string, liveOK bool, maps []TableMapping, fallback []string, dbName string) ([]TableMapping, []string) {
	scoped := mappingsScopedToDB(maps, dbName)
	saved := TablesForShardDB(maps, fallback, dbName)
	if len(maps) == 0 || !liveOK {
		return scoped, saved
	}
	kept, tables := MappingsResolvedForDB(live, maps, dbName)
	if len(tables) == 0 {
		return scoped, saved
	}
	return kept, tables
}

// MappingsResolvedForDB 按库范围和该库现表解析映射。解析结果为空的映射不进入该库。
func MappingsResolvedForDB(live []string, maps []TableMapping, db string) ([]TableMapping, []string) {
	var kept []TableMapping
	var tables []string
	seen := map[string]struct{}{}
	for _, m := range maps {
		if !MappingAppliesToDB(m, db) {
			continue
		}
		src := ResolveMappingSourceTables(live, m)
		if len(src) == 0 {
			continue
		}
		cp := m
		cp.SourceTables = src
		cp.SourceDbNames = nil
		cp.SourceDbScope = ""
		kept = append(kept, cp)
		for _, t := range src {
			k := strings.ToLower(t)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			tables = append(tables, t)
		}
	}
	return kept, tables
}

// MergeResolvedMappings 把本次解析到、子任务还没有的源表补进已有映射。
// 已有 source_tables、kafka topic、Routine Load 保持不动。
func MergeResolvedMappings(existing, resolved []TableMapping) ([]TableMapping, bool) {
	out := append([]TableMapping(nil), existing...)
	changed := false
	for _, r := range resolved {
		tgt := strings.ToLower(strings.TrimSpace(r.TargetTable))
		idx := -1
		if tgt != "" {
			for i := range out {
				if strings.ToLower(strings.TrimSpace(out[i].TargetTable)) == tgt {
					idx = i
					break
				}
			}
		}
		if idx < 0 {
			cp := r
			cp.KafkaTopics = nil
			cp.RoutineLoadName = ""
			cp.RoutineLoadStatus = ""
			out = append(out, cp)
			changed = true
			continue
		}
		have := map[string]struct{}{}
		for _, s := range out[idx].SourceTables {
			have[strings.ToLower(strings.TrimSpace(s))] = struct{}{}
		}
		for _, s := range r.SourceTables {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if _, ok := have[strings.ToLower(s)]; ok {
				continue
			}
			out[idx].SourceTables = append(out[idx].SourceTables, s)
			have[strings.ToLower(s)] = struct{}{}
			changed = true
		}
	}
	return out, changed
}

func intersectFold(a, b []string) []string {
	want := map[string]struct{}{}
	for _, s := range b {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" {
			want[s] = struct{}{}
		}
	}
	var out []string
	seen := map[string]struct{}{}
	for _, s := range a {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, ok := want[k]; !ok {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func TablesForShardDB(maps []TableMapping, fallback []string, db string) []string {
	if len(maps) == 0 {
		return cleanStringSlice(fallback)
	}
	var out []string
	for _, m := range maps {
		if !MappingAppliesToDB(m, db) {
			continue
		}
		src := cleanStringSlice(m.SourceTables)
		if len(src) == 0 && strings.TrimSpace(m.TargetTable) != "" {
			src = []string{m.TargetTable}
		}
		out = append(out, src...)
	}
	return cleanStringSlice(out)
}

func ValidateMappingShardScopes(maps []TableMapping, taskDBs []string) error {
	taskDBs = cleanStringSlice(taskDBs)
	if len(taskDBs) == 0 {
		return nil
	}
	for _, m := range maps {
		names := cleanStringSlice(m.SourceDbNames)
		if len(names) == 0 {
			continue
		}
		label := strings.TrimSpace(m.TargetTable)
		if label == "" && len(m.SourceTables) > 0 {
			label = m.SourceTables[0]
		}
		for _, db := range names {
			if !containsFold(taskDBs, db) {
				return fmt.Errorf("映射 %q 的 source_db_names 含非法库 %q（须为任务级分库子集）", label, db)
			}
		}
	}
	return nil
}

// FormatShardPrecheckRepOnlyMessage 分库预检通过文案：仅代表库假定表结构一致，跳过其余分库连库抽检。
func FormatShardPrecheckRepOnlyMessage(shardDBs []string, representative string) string {
	nonRep := len(shardDBs) - 1
	if nonRep < 0 {
		nonRep = 0
	}
	rep := strings.TrimSpace(representative)
	return fmt.Sprintf("共 %d 库（%s）；源表按代表库 %s 校验（假定各分库表结构一致，已跳过其余 %d 个分库连库抽检）",
		len(shardDBs), JoinSample(shardDBs, 20), rep, nonRep)
}
