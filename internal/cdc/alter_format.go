package cdc

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"auto-dba/internal/store"
)

// TaskMessageFormat keeps an absent schema distinct from an explicit without_schema.
// A missing setting can only be resolved per table, against the live mapping.
type TaskMessageFormat struct {
	Mode        string   `json:"debezium_mode,omitempty"`
	SchemaMode  string   `json:"message_schema_mode,omitempty"`
	Source      string   `json:"source"`
	JSONPaths   []string `json:"jsonpaths,omitempty"`
	InputColumn string   `json:"input_column,omitempty"`
}

func ResolveTaskMessageFormat(st *store.DB, extra map[string]string) TaskMessageFormat {
	return resolveTaskFormat(extra, func(id string) (string, error) {
		if st == nil {
			return "", sql.ErrNoRows
		}
		// GetConnector normalizes a missing value to without_schema before returning it.
		var mode string
		err := st.QueryRow("SELECT COALESCE(message_schema_mode,'') FROM tbl_connectors WHERE id=?", id).Scan(&mode)
		return mode, err
	})
}

func resolveTaskFormat(extra map[string]string, lookup func(string) (string, error)) TaskMessageFormat {
	clean := func(s string) string {
		s = strings.TrimSpace(s)
		if s == "null" {
			return ""
		}
		return s
	}
	f := TaskMessageFormat{Mode: strings.ToLower(clean(extra["debezium_mode"])), SchemaMode: strings.ToLower(clean(extra["message_schema_mode"])), Source: "任务配置"}
	if f.SchemaMode != "" {
		return f
	}
	if id := clean(extra["connector_id"]); id != "" {
		v, err := lookup(id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			f.Source = fmt.Sprintf("Connector %s 查询失败", id)
			return f
		}
		if err == nil && clean(v) != "" {
			f.SchemaMode = strings.ToLower(clean(v))
			f.Source = "Connector " + id
			return f
		}
	}
	f.Source = "待核对 Routine Load"
	return f
}

func liveMappingPaths(create string) ([]string, error) {
	match := mappingPaths.FindStringSubmatch(create)
	if match == nil {
		if strings.Contains(strings.ToLower(create), `"jsonpaths"`) {
			return nil, fmt.Errorf("无法解析现有 jsonpaths")
		}
		return nil, nil
	}
	if match[1] == "" {
		return nil, nil
	}
	var paths []string
	raw := match[1]
	// SHOW CREATE may return either a JSON array or a SQL-escaped JSON array.
	if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(raw, "[")), `\"`) {
		if err := json.Unmarshal([]byte(`"`+raw+`"`), &raw); err != nil {
			return nil, fmt.Errorf("无法解析 jsonpaths 转义字符")
		}
	}
	if err := json.Unmarshal([]byte(raw), &paths); err != nil {
		return nil, fmt.Errorf("现有 jsonpaths 不是有效的路径数组")
	}
	return paths, nil
}

var readsPayload = regexp.MustCompile("(?i)\\bget_json_string\\s*\\(\\s*`?payload`?\\s*,")

// JSONPaths 按位置对应 COLUMNS 中的输入列，赋值表达式不占位置。
func mappingFormat(in AlterRLInput, paths []string, parts []string) (TaskMessageFormat, error) {
	f := TaskMessageFormat{Mode: in.Mode, SchemaMode: in.SchemaMode, Source: defaultStr(in.SchemaSource, "任务配置")}
	f.JSONPaths = paths
	problem := func(reason string) (TaskMessageFormat, error) {
		actual := "空"
		if len(paths) > 0 {
			b, _ := json.Marshal(paths)
			actual = string(b)
		}
		return f, fmt.Errorf("父任务 %s（%s / %s，%s），实际 jsonpaths=%s：%s", defaultStr(in.ParentID, in.SourceDB), defaultStr(f.Mode, "未知模式"), defaultStr(f.SchemaMode, "未知格式"), f.Source, actual, reason)
	}
	var inputs, names []string
	for _, part := range parts {
		if strings.Contains(part, "=") {
			continue
		}
		input := strings.TrimSpace(part)
		name := strings.Trim(input, "`")
		if len(paths) > 0 {
			if !rlNameRE.MatchString(name) || (input != name && input != "`"+name+"`") {
				return problem("输入列名无效：" + input)
			}
			if slices.Contains(names, strings.ToLower(name)) {
				return problem("输入列名重复：" + input)
			}
		}
		inputs = append(inputs, input)
		names = append(names, strings.ToLower(name))
	}
	if len(paths) > 0 && len(inputs) != len(paths) {
		return problem(fmt.Sprintf("路径数量 %d 与输入列数量 %d 不一致", len(paths), len(inputs)))
	}
	if f.SchemaMode == "" {
		switch {
		case slices.Contains(f.JSONPaths, "$.payload"):
			f.SchemaMode = "with_schema"
		case slices.Contains(f.JSONPaths, "$.after") && slices.Contains(f.JSONPaths, "$.source"):
			f.SchemaMode = "without_schema"
		case len(paths) == 0:
			if !slices.Contains(names, "__deleted") && !(slices.Contains(names, "__source_db") && slices.Contains(names, "__source_table")) {
				return problem("缺少消息格式和可核实的扁平映射，请核对 Connector")
			}
			f.SchemaMode = "without_schema"
		default:
			return problem("无法从现有路径判断消息格式")
		}
		f.Source = "Routine Load 映射"
	}
	if f.SchemaMode != "with_schema" && f.SchemaMode != "without_schema" {
		return problem("不支持的消息格式")
	}
	if f.Mode == "" {
		if f.SchemaMode == "with_schema" {
			return problem("仅凭 $.payload 无法区分 after_only 与 before_after，请核对 Debezium 模式")
		}
		if len(paths) == 0 {
			f.Mode = ModeAfterOnly
		} else {
			f.Mode = ModeBeforeAfter
		}
	}
	if f.Mode != ModeAfterOnly && f.Mode != ModeBeforeAfter {
		return problem("不支持的 Debezium 模式")
	}
	if f.SchemaMode == "without_schema" && f.Mode == ModeAfterOnly {
		if len(paths) > 0 {
			return problem("预期 jsonpaths=空，请核对消息格式和作业路径")
		}
		if len(inputs) == 0 || slices.Equal(names, []string{"payload"}) || slices.Equal(names, []string{"payload", "source_data"}) {
			return problem("无法确认扁平输入列，请核对 COLUMNS")
		}
		return f, nil
	}
	root := "$.payload"
	if f.SchemaMode == "without_schema" {
		root = "$.after"
	}
	for i, path := range f.JSONPaths {
		if path == root {
			if f.InputColumn != "" {
				return problem("存在多个完整 " + root + "，无法唯一定位输入列")
			}
			f.InputColumn = inputs[i]
			continue
		}
		if strings.HasPrefix(path, root+".") || strings.HasPrefix(path, root+"[") {
			continue
		}
		if root == "$.after" && (path == "$.source" || strings.HasPrefix(path, "$.source.") || path == "$.before" || strings.HasPrefix(path, "$.before.")) {
			continue
		}
		return problem("路径 " + path + " 与消息格式不一致，请核对作业路径")
	}
	if f.InputColumn == "" {
		return problem("缺少完整 " + root + "，无法安全追加字段")
	}
	if !strings.EqualFold(strings.Trim(f.InputColumn, "`"), "payload") && readsPayload.MatchString(strings.Join(parts, ", ")) {
		return problem("现有表达式预期输入列为 payload，请核对路径与输入列是否依次对应")
	}
	return f, nil
}

func sharedMappingFormat(members []AlterRLInput, create string, parts []string) (TaskMessageFormat, error) {
	paths, err := liveMappingPaths(create)
	if err != nil {
		return TaskMessageFormat{}, err
	}
	var first TaskMessageFormat
	for i, in := range members {
		f, err := mappingFormat(in, paths, parts)
		if err != nil {
			return f, err
		}
		if i == 0 {
			first = f
			continue
		}
		if first.Mode != f.Mode || first.SchemaMode != f.SchemaMode {
			return f, fmt.Errorf("共用作业的父任务 %s（%s / %s）与 %s（%s / %s）消息结构不一致", members[0].ParentID, first.Mode, first.SchemaMode, in.ParentID, f.Mode, f.SchemaMode)
		}
		if first.Source != f.Source {
			first.Source = "各父任务分别核验"
		}
	}
	return first, nil
}
