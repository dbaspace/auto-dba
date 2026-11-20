package handler

import (
	"encoding/json"
	"sort"
	"strings"

	"auto-dba/internal/cdc"
	"auto-dba/internal/store"
)

func hydrateCDCFromMap(raw map[string]any) store.CDCTask {
	if raw == nil {
		raw = map[string]any{}
	}
	desc := jsonAnyString(raw["description"])
	text, extra := splitCDCDescMap(desc)
	if extra == nil {
		extra = map[string]any{}
	}
	mergeFlatCDCFields(raw, extra)
	t := store.CDCTask{
		ID:          jsonAnyString(raw["id"]),
		Name:        firstNonEmpty(jsonAnyString(raw["name"]), jsonAnyString(raw["task_name"])),
		TaskType:    jsonAnyString(raw["task_type"]),
		SourceID:    firstNonEmpty(jsonAnyString(raw["source_instance_id"]), jsonAnyString(extra["source_instance_id"])),
		TargetID:    firstNonEmpty(jsonAnyString(raw["target_instance_id"]), jsonAnyString(extra["target_instance_id"])),
		SourceDB:    firstNonEmpty(jsonAnyString(raw["source_db"]), jsonAnyString(raw["source_db_name"]), jsonAnyString(extra["source_db"]), jsonAnyString(extra["representative_db"])),
		TargetDB:    firstNonEmpty(jsonAnyString(raw["target_db"]), jsonAnyString(raw["target_db_name"]), jsonAnyString(extra["target_db"])),
		ParentID:    firstNonEmpty(jsonAnyString(raw["parent_id"]), jsonAnyString(raw["parent_task_id"])),
		Description: encodeCDCExtraJSON(text, extra),
	}
	return t
}

// alterSchemaForParent 把按父任务分组的待补字段和改过的迁移 SQL 落到该父任务的子任务上，
// 并去掉分组数据，避免串到其它父任务。没有分组数据时原样返回。
func alterSchemaForParent(desc, parentID string) string {
	text, extra := splitCDCDescMap(desc)
	byParent, _ := extra["alter_schema_tables_by_parent"].(map[string]any)
	overrides, _ := extra["alter_schema_sql_overrides"].(map[string]any)
	if byParent == nil && overrides == nil {
		return desc
	}
	if v, ok := byParent[parentID]; ok && v != nil {
		extra["alter_schema_tables"] = v
	}
	if s := strings.TrimSpace(jsonAnyString(overrides[parentID])); s != "" {
		extra["alter_schema_sql_override"] = s
	} else {
		delete(extra, "alter_schema_sql_override")
	}
	delete(extra, "alter_schema_tables_by_parent")
	delete(extra, "alter_schema_sql_overrides")
	return encodeCDCExtraJSON(text, extra)
}

// alterSchemaParentHasColumns 提交带了按父任务分组的待补字段时，判断该父任务是否还有要补的字段。
// 没带分组数据时返回 true，按原逻辑处理。
func alterSchemaParentHasColumns(raw map[string]any, parentID string) bool {
	byParent, ok := raw["alter_schema_tables_by_parent"].(map[string]any)
	if !ok || byParent == nil {
		return true
	}
	for _, it := range jsonAnySlice(byParent[parentID]) {
		m, _ := it.(map[string]any)
		if len(jsonAnySlice(m["columns"])) > 0 {
			return true
		}
	}
	return false
}

type alterParentGroup struct {
	Primary *store.CDCTask
	Members []*store.CDCTask
}

// alterParentTargetTables 该父任务要补字段的目标表；没带分组数据时用公共的 alter_schema_tables。
func alterParentTargetTables(raw map[string]any, parentID string, common []string) []string {
	byParent, ok := raw["alter_schema_tables_by_parent"].(map[string]any)
	if !ok || byParent == nil {
		return common
	}
	var out []string
	for _, it := range jsonAnySlice(byParent[parentID]) {
		m, _ := it.(map[string]any)
		if len(jsonAnySlice(m["columns"])) == 0 {
			continue
		}
		out = append(out, jsonAnyString(m["target_table"]))
	}
	return out
}

// groupAlterParentsByTarget 目标实例、目标库和待补字段的目标表都相同的父任务（分库）合并为一组，
// 组内第一个为主父任务。目标信息不全的父任务单独成组。
func groupAlterParentsByTarget(parents []*store.CDCTask, tablesOf func(p *store.CDCTask) []string) []alterParentGroup {
	var groups []alterParentGroup
	index := map[string]int{}
	for _, p := range parents {
		key := alterGroupKey(p, tablesOf(p))
		if key == "" {
			groups = append(groups, alterParentGroup{Primary: p})
			continue
		}
		if i, ok := index[key]; ok {
			groups[i].Members = append(groups[i].Members, p)
			continue
		}
		index[key] = len(groups)
		groups = append(groups, alterParentGroup{Primary: p})
	}
	return groups
}

func alterGroupKey(p *store.CDCTask, tables []string) string {
	tid := strings.ToLower(strings.TrimSpace(p.TargetID))
	tdb := strings.ToLower(strings.TrimSpace(p.TargetDB))
	if tid == "" || tdb == "" {
		return ""
	}
	names := make([]string, 0, len(tables))
	for _, t := range tables {
		if s := strings.ToLower(strings.TrimSpace(t)); s != "" {
			names = append(names, s)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return tid + "\x00" + tdb + "\x00" + strings.Join(uniqueNonEmpty(names), ",")
}

// mergeAlterShardDesc 把同组成员的待补字段合并到主父任务名下，并记下成员父任务，
// 执行时 ALTER 只做一次，各成员的 Routine Load 在同一任务里逐个重建。
func mergeAlterShardDesc(desc, primaryID string, members []*store.CDCTask) string {
	if len(members) == 0 {
		return desc
	}
	text, extra := splitCDCDescMap(desc)
	byParent, _ := extra["alter_schema_tables_by_parent"].(map[string]any)
	shards := make([]any, 0, len(members))
	if byParent != nil {
		lists := []any{byParent[primaryID]}
		for _, m := range members {
			lists = append(lists, byParent[m.ID])
		}
		byParent[primaryID] = mergeAlterTableEntries(lists...)
		extra["alter_schema_tables_by_parent"] = byParent
	}
	for _, m := range members {
		entry := map[string]any{"parent_id": m.ID, "source_db": m.SourceDB}
		if byParent != nil {
			entry["tables"] = jsonAnySlice(byParent[m.ID])
		}
		shards = append(shards, entry)
	}
	extra["alter_schema_shard_parents"] = shards
	return encodeCDCExtraJSON(text, extra)
}

// mergeAlterTableEntries 按目标表合并待补字段条目：列按名字去重，源表取并集。
func mergeAlterTableEntries(lists ...any) []any {
	var out []any
	byTable := map[string]map[string]any{}
	for _, list := range lists {
		for _, it := range jsonAnySlice(list) {
			m, _ := it.(map[string]any)
			if m == nil {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(jsonAnyString(m["target_table"])))
			cur, ok := byTable[key]
			if !ok {
				cur = map[string]any{}
				for k, v := range m {
					cur[k] = v
				}
				cur["columns"] = []any{}
				cur["source_tables"] = []any{}
				byTable[key] = cur
				out = append(out, cur)
			}
			seen := map[string]struct{}{}
			for _, c := range jsonAnySlice(cur["columns"]) {
				cm, _ := c.(map[string]any)
				seen[strings.ToLower(jsonAnyString(cm["name"]))] = struct{}{}
			}
			cols := jsonAnySlice(cur["columns"])
			for _, c := range jsonAnySlice(m["columns"]) {
				cm, _ := c.(map[string]any)
				name := strings.ToLower(jsonAnyString(cm["name"]))
				if _, dup := seen[name]; dup || name == "" {
					continue
				}
				seen[name] = struct{}{}
				cols = append(cols, c)
			}
			cur["columns"] = cols
			srcs := jsonAnyStringSlice(cur["source_tables"])
			srcs = uniqueNonEmpty(append(srcs, jsonAnyStringSlice(m["source_tables"])...))
			anySrcs := make([]any, 0, len(srcs))
			for _, s := range srcs {
				anySrcs = append(anySrcs, s)
			}
			cur["source_tables"] = anySrcs
		}
	}
	return out
}

func splitCDCDescMap(desc string) (text string, extra map[string]any) {
	idx := strings.Index(desc, cdcExtraPrefix)
	if idx < 0 {
		return strings.TrimSpace(desc), map[string]any{}
	}
	text = strings.TrimSpace(desc[:idx])
	extra = parseCDCExtraMap(desc)
	if extra == nil {
		extra = map[string]any{}
	}
	return text, extra
}

func mergeFlatCDCFields(raw, extra map[string]any) {
	if raw == nil || extra == nil {
		return
	}
	copyKey := func(dest string, aliases ...string) {
		for _, k := range aliases {
			if k == "description" {
				continue
			}
			v, ok := raw[k]
			if !ok || v == nil {
				continue
			}
			if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
				continue
			}
			extra[dest] = v
			return
		}
	}
	copyKey("env", "env")
	copyKey("source_host", "source_host")
	copyKey("source_port", "source_port")
	copyKey("source_instance_id", "source_instance_id")
	copyKey("target_instance_id", "target_instance_id")
	copyKey("source_schema", "source_schema")
	copyKey("source_scope_mode", "source_scope_mode")
	copyKey("source_db_prefix", "source_db_prefix")
	copyKey("source_db_names", "source_db_names")
	copyKey("shard_db", "shard_db")
	copyKey("representative_db", "representative_db", "source_db", "source_db_name")
	copyKey("connector_id", "connector_id")
	copyKey("connect_base_url", "connect_base_url")
	copyKey("message_schema_mode", "message_schema_mode")
	copyKey("debezium_mode", "debezium_mode")
	copyKey("snapshot_mode", "snapshot_mode")
	copyKey("filter_delete_events", "filter_delete_events")
	copyKey("kafka_bootstrap_servers", "kafka_bootstrap_servers")
	copyKey("routine_load_parallelism", "routine_load_parallelism")
	copyKey("kafka_topic_partitions", "kafka_topic_partitions")
	copyKey("kafka_topic_replication_factor", "kafka_topic_replication_factor")
	copyKey("sr_auto_buckets", "sr_auto_buckets")
	copyKey("sr_replication_num", "sr_replication_num")
	copyKey("sr_dynamic_partition_enable", "sr_dynamic_partition_enable")
	copyKey("sr_partition_column", "sr_partition_column")
	copyKey("sr_dynamic_partition", "sr_dynamic_partition")
	copyKey("auto_create_table", "auto_create_table")
	copyKey("key_model", "key_model", "table_model")
	copyKey("publication_name", "publication_name")
	copyKey("slot_name", "slot_name")
	copyKey("connector_name", "connector_name")
	copyKey("topic_prefix", "topic_prefix")
	copyKey("debezium_template", "debezium_template")
	copyKey("debezium_config", "debezium_config")
	copyKey("alter_schema_tables", "alter_schema_tables")
	copyKey("alter_schema_tables_by_parent", "alter_schema_tables_by_parent")
	copyKey("alter_schema_sql_overrides", "alter_schema_sql_overrides")
	copyKey("alter_schema_exec_mode", "alter_schema_exec_mode")
	copyKey("alter_columns", "alter_columns")
	copyKey("table_map", "table_map")
	copyKey("sql_overrides", "sql_overrides")
	copyKey("kafka_default_offsets", "kafka_default_offsets")

	if maps := cdcMappingsFromAny(raw["mappings"]); len(maps) > 0 {
		extra["mappings"] = maps
	} else if looksLikeMappingList(raw["tables"]) {
		maps = cdcMappingsFromAny(raw["tables"])
		if len(maps) > 0 {
			extra["mappings"] = maps
		}
	}
	if names := jsonAnyStringSlice(raw["tables"]); len(names) > 0 && !looksLikeMappingList(raw["tables"]) {
		extra["tables"] = names
	} else if maps := cdc.ParseMappingsJSON(mustJSON(extra["mappings"])); len(maps) > 0 {
		var tables []string
		for _, m := range maps {
			tables = append(tables, m.SourceTables...)
		}
		if len(tables) > 0 && extra["tables"] == nil {
			extra["tables"] = tables
		}
	}
}

func looksLikeMappingList(v any) bool {
	if v == nil {
		return false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	var maps []map[string]any
	if json.Unmarshal(b, &maps) != nil || len(maps) == 0 {
		return false
	}
	_, hasTarget := maps[0]["target_table"]
	_, hasSrc := maps[0]["source_tables"]
	_, hasTgtName := maps[0]["target_table_name"]
	return hasTarget || hasSrc || hasTgtName
}

func mustJSON(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func cdcReviewersFromMap(raw map[string]any) []string {
	return []string{
		jsonAnyString(raw["reviewer"]),
		jsonAnyString(raw["approver"]),
		jsonAnyString(raw["assigned_to"]),
	}
}

func cdcParentIDsFromMap(raw map[string]any) []string {
	ids := uniqueNonEmpty(append(jsonAnyStringSlice(raw["parent_ids"]), jsonAnyStringSlice(raw["parent_task_ids"])...))
	if id := firstNonEmpty(jsonAnyString(raw["parent_id"]), jsonAnyString(raw["parent_task_id"])); id != "" {
		ids = uniqueNonEmpty(append([]string{id}, ids...))
	}
	return ids
}
