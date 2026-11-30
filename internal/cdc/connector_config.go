package cdc

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"auto-dba/internal/store"
)

const (
	VersionSourceUISave       = "ui_save"
	VersionSourceRestore      = "restore"
	VersionSourceAddTable     = "add_table"
	VersionSourceRemoveTable  = "remove_table"
	VersionSourceReinit       = "reinit"
	VersionSourceRepairSource = "repair_source"
	VersionSourceBatchConfig  = "batch_config"
	VersionKeepN              = 50
	connectorMaskValue        = "********"
)

var sensitiveKeyRE = regexp.MustCompile(`(?i)password|secret|token|credential`)

func VersionTaskID(t *store.CDCTask) string {
	if t == nil {
		return ""
	}
	if p := strings.TrimSpace(t.ParentID); p != "" {
		return p
	}
	return t.ID
}

func IsSensitiveConfigKey(key string) bool {
	return sensitiveKeyRE.MatchString(key)
}

func ParseConfigMap(raw string) map[string]string {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return out
	}
	for k, v := range obj {
		switch x := v.(type) {
		case string:
			out[k] = x
		case nil:
			out[k] = ""
		default:
			b, _ := json.Marshal(x)
			out[k] = string(b)
		}
	}
	return out
}

func CurrentConfigFromExtra(extra map[string]string) map[string]string {
	if extra == nil {
		return map[string]string{}
	}
	return ParseConfigMap(extra["debezium_config"])
}

func MarshalConfigMap(cfg map[string]string) string {
	if cfg == nil {
		cfg = map[string]string{}
	}
	b, _ := json.Marshal(cfg)
	return string(b)
}

func ConfigMapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func MaskConfigMap(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if IsSensitiveConfigKey(k) {
			out[k] = connectorMaskValue
			continue
		}
		out[k] = v
	}
	return out
}

func MergeConfigForUpdate(incoming, current map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range incoming {
		if IsSensitiveConfigKey(k) && (strings.TrimSpace(v) == connectorMaskValue || strings.TrimSpace(v) == MaskedPassword || strings.TrimSpace(v) == "") {
			if orig, ok := current[k]; ok {
				out[k] = orig
				continue
			}
		}
		out[k] = v
	}
	return out
}

func ConfigKeyCount(cfg map[string]string) int {
	return len(cfg)
}

type ConfigDiff struct {
	Added   []string            `json:"added"`
	Removed []string            `json:"removed"`
	Changed []ConfigDiffChanged `json:"changed"`
}

type ConfigDiffChanged struct {
	Key        string `json:"key"`
	Current    string `json:"current"`
	Historical string `json:"historical"`
}

func DiffConfigMaps(current, historical map[string]string) ConfigDiff {
	if current == nil {
		current = map[string]string{}
	}
	if historical == nil {
		historical = map[string]string{}
	}
	out := ConfigDiff{}
	for k := range current {
		hv, ok := historical[k]
		if !ok {
			out.Added = append(out.Added, k)
			continue
		}
		cv, hvShow := current[k], hv
		if IsSensitiveConfigKey(k) {
			cv, hvShow = connectorMaskValue, connectorMaskValue
		}
		if current[k] != hv {
			out.Changed = append(out.Changed, ConfigDiffChanged{Key: k, Current: cv, Historical: hvShow})
		}
	}
	for k := range historical {
		if _, ok := current[k]; !ok {
			out.Removed = append(out.Removed, k)
		}
	}
	return out
}

func QualifyTableInclude(schema, table string) string {
	table = strings.TrimSpace(table)
	if table == "" {
		return ""
	}
	if strings.Contains(table, ".") {
		return table
	}
	schema = strings.TrimSpace(schema)
	if schema == "" {
		schema = "public"
	}
	return schema + "." + table
}

func MergeTableIncludeList(current, schema string, tables []string) string {
	list := SplitTableIncludeList(current)
	seen := map[string]struct{}{}
	for _, t := range list {
		seen[strings.ToLower(t)] = struct{}{}
	}
	for _, t := range tables {
		q := QualifyTableInclude(schema, t)
		if q == "" {
			continue
		}
		if _, ok := seen[strings.ToLower(q)]; ok {
			continue
		}
		seen[strings.ToLower(q)] = struct{}{}
		list = append(list, q)
	}
	return strings.Join(list, ",")
}

// MergeAddTableConnectorConfig 将加表 mappings 合并进父 Connector 配置：
// 分表组写入 regex include.list + ByLogicalTableRouter（transforms 链必须含逻辑名）；
// 普通表追加字面表名。返回是否有实质变更。
func MergeAddTableConnectorConfig(cfg map[string]string, schema string, tables []string, mappings []TableMapping) bool {
	if cfg == nil {
		return false
	}
	plain, shards := SplitMappings(mappings, tables)
	beforeInclude := cfg["table.include.list"]
	beforeTransforms := cfg["transforms"]
	beforeFP := shardRouterFingerprint(cfg, shards)

	added := SplitTableIncludeList(buildTableIncludeListWithShards(schema, plain, shards))
	cfg["table.include.list"] = MergeTableIncludeList(beforeInclude, schema, added)
	if len(shards) > 0 {
		applyShardRouterTransforms(cfg, shards)
	}
	return cfg["table.include.list"] != beforeInclude ||
		cfg["transforms"] != beforeTransforms ||
		shardRouterFingerprint(cfg, shards) != beforeFP
}

func shardRouterFingerprint(cfg map[string]string, shards []ShardGroup) string {
	if cfg == nil || len(shards) == 0 {
		return ""
	}
	var b strings.Builder
	for _, sg := range shards {
		name := sanitizeIdent(sg.LogicalName)
		if name == "" {
			continue
		}
		b.WriteString(name)
		b.WriteByte('=')
		b.WriteString(cfg["transforms."+name+".type"])
		b.WriteByte('|')
		b.WriteString(cfg["transforms."+name+".topic.regex"])
		b.WriteByte('|')
		b.WriteString(cfg["transforms."+name+".topic.replacement"])
		b.WriteByte('|')
		b.WriteString(cfg["transforms."+name+".key.field.name"])
		b.WriteByte(';')
	}
	return b.String()
}

func RemoveFromTableIncludeList(current, schema string, tables []string) string {
	drop := map[string]struct{}{}
	for _, t := range tables {
		q := QualifyTableInclude(schema, t)
		if q != "" {
			drop[strings.ToLower(q)] = struct{}{}
		}
		if n := strings.TrimSpace(t); n != "" {
			drop[strings.ToLower(n)] = struct{}{}
		}
	}
	var out []string
	for _, t := range SplitTableIncludeList(current) {
		if _, ok := drop[strings.ToLower(t)]; ok {
			continue
		}
		out = append(out, t)
	}
	return strings.Join(out, ",")
}

func SplitTableIncludeList(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func TableIncludeDelta(current, historical map[string]string) (add, drop []string) {
	cur := SplitTableIncludeList(current["table.include.list"])
	hist := SplitTableIncludeList(historical["table.include.list"])
	curSet := map[string]bool{}
	for _, t := range cur {
		curSet[t] = true
	}
	histSet := map[string]bool{}
	for _, t := range hist {
		histSet[t] = true
	}
	for _, t := range hist {
		if !curSet[t] {
			add = append(add, t)
		}
	}
	for _, t := range cur {
		if !histSet[t] {
			drop = append(drop, t)
		}
	}
	return add, drop
}

// ApplySourceEndpoint 只改连接地址，不动槽名、publication、表清单和账号。
func ApplySourceEndpoint(cfg map[string]string, host string, port int) {
	if cfg == nil {
		return
	}
	host = strings.TrimSpace(host)
	if host != "" {
		cfg["database.hostname"] = host
	}
	if port > 0 {
		cfg["database.port"] = strconv.Itoa(port)
	}
}

func WriteTaskExtraFields(st *store.DB, t *store.CDCTask, fields map[string]string) error {
	if st == nil || t == nil || len(fields) == 0 {
		return nil
	}
	extra := parseTaskExtra(t.Description)
	for k, v := range fields {
		extra[k] = v
	}
	text, _ := splitCDCDesc(t.Description)
	b, _ := json.Marshal(extra)
	t.Description = strings.TrimSpace(text + "\n-- auto-dba-cdc:" + string(b))
	return st.UpdateCDCDescription(t.ID, t.Description)
}

func WriteTaskDebeziumConfig(st *store.DB, t *store.CDCTask, cfg map[string]string) error {
	if st == nil || t == nil {
		return nil
	}
	extra := parseTaskExtra(t.Description)
	extra["debezium_config"] = MarshalConfigMap(cfg)
	text, _ := splitCDCDesc(t.Description)
	b, _ := json.Marshal(extra)
	t.Description = strings.TrimSpace(text + "\n-- auto-dba-cdc:" + string(b))
	return st.UpdateCDCDescription(t.ID, t.Description)
}

// 批量配置不允许改写各任务自己的连接身份、库表范围和 Connector 类型。
var batchPrivateConfigKeys = map[string]struct{}{
	"database.hostname":   {},
	"database.port":       {},
	"database.user":       {},
	"database.password":   {},
	"database.dbname":     {},
	"slot.name":           {},
	"publication.name":    {},
	"topic.prefix":        {},
	"table.include.list":  {},
	"schema.include.list": {},
	"column.include.list": {},
	"name":                {},
	"connector.class":     {},
}

// IsBatchPrivateConfigKey 这些 key 属于单个任务的连接身份或库表范围，不能批量改。
func IsBatchPrivateConfigKey(key string) bool {
	_, ok := batchPrivateConfigKeys[strings.TrimSpace(key)]
	return ok
}

// BatchConfigItem 一次批量新增、修改或删除里的一个 key。
type BatchConfigItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ValidateBatchConfigItems 拒绝空 key、重复 key 和任务私有项。删除不要求 value。
func ValidateBatchConfigItems(op string, items []BatchConfigItem) error {
	op = strings.ToLower(strings.TrimSpace(op))
	if op != "set" && op != "delete" {
		return fmt.Errorf("操作只支持新增/修改或删除")
	}
	if len(items) == 0 {
		return fmt.Errorf("请填写配置项")
	}
	seen := map[string]struct{}{}
	for _, it := range items {
		key := strings.TrimSpace(it.Key)
		if key == "" {
			return fmt.Errorf("配置 key 不能为空")
		}
		if _, ok := seen[key]; ok {
			return fmt.Errorf("配置 key 重复：%s", key)
		}
		seen[key] = struct{}{}
		if _, ok := batchPrivateConfigKeys[key]; ok {
			return fmt.Errorf("不能批量修改 %s", key)
		}
	}
	return nil
}

// PatchConnectorConfig 只改指定 key。设置时已是目标值则不动；删除时没有该 key 则不动。
// 各 Connector 上现有 value 可以不同。
func PatchConnectorConfig(cfg map[string]string, op string, items []BatchConfigItem) (map[string]string, bool) {
	out := map[string]string{}
	for k, v := range cfg {
		out[k] = v
	}
	changed := false
	if strings.ToLower(strings.TrimSpace(op)) == "delete" {
		for _, it := range items {
			key := strings.TrimSpace(it.Key)
			if _, ok := out[key]; !ok {
				continue
			}
			delete(out, key)
			changed = true
		}
		return out, changed
	}
	for _, it := range items {
		key := strings.TrimSpace(it.Key)
		if cur, ok := out[key]; ok && cur == it.Value {
			continue
		}
		out[key] = it.Value
		changed = true
	}
	return out, changed
}

// BatchConfigAlreadyDone 全部 Connector 都不用改时，该任务不进工单。
func BatchConfigAlreadyDone(cfgs []map[string]string, op string, items []BatchConfigItem) bool {
	if len(cfgs) == 0 {
		return false
	}
	for _, cfg := range cfgs {
		if _, changed := PatchConnectorConfig(cfg, op, items); changed {
			return false
		}
	}
	return true
}

// ParseBatchConfigPatch 从子任务描述读取操作和配置项。
func ParseBatchConfigPatch(desc string) (string, []BatchConfigItem, error) {
	extra := parseTaskExtra(desc)
	op := strings.ToLower(strings.TrimSpace(extra["config_patch_op"]))
	var items []BatchConfigItem
	raw := strings.TrimSpace(extra["config_patch_items"])
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			return "", nil, fmt.Errorf("配置项无法解析")
		}
	}
	if err := ValidateBatchConfigItems(op, items); err != nil {
		return "", nil, err
	}
	return op, items, nil
}

func SaveConnectorConfigVersionIfChanged(st *store.DB, taskID string, before map[string]string, source, operator, ip string) (int, error) {
	if st == nil || strings.TrimSpace(taskID) == "" {
		return 0, nil
	}
	if before == nil {
		before = map[string]string{}
	}
	latest, err := st.GetLatestCDCConnectorVersion(taskID)
	if err != nil {
		return 0, err
	}
	if latest != nil && ConfigMapsEqual(before, ParseConfigMap(latest.ConfigJSON)) {
		return 0, nil
	}
	row := &store.CDCConnectorConfigVersion{
		TaskID:       taskID,
		ConfigJSON:   MarshalConfigMap(before),
		ChangeSource: source,
		Operator:     operator,
		OperatorIP:   ip,
	}
	if err := st.InsertCDCConnectorVersion(row); err != nil {
		return 0, err
	}
	_ = st.PruneCDCConnectorVersions(taskID, VersionKeepN)
	return row.VersionNo, nil
}
