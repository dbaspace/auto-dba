package cdc

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"auto-dba/internal/store"
)

// TaskMessageFormat keeps an absent schema distinct from an explicit without_schema.
// A missing setting can only be resolved per table, against the live mapping.
type TaskMessageFormat struct {
	Mode       string `json:"debezium_mode,omitempty"`
	SchemaMode string `json:"message_schema_mode,omitempty"`
	Source     string `json:"source"`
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

const (
	payloadPaths  = `["$.payload"]`
	envelopePaths = `["$.after","$.source"]`
)

func liveMappingPaths(create string) (string, error) {
	match := mappingPaths.FindStringSubmatch(create)
	if match == nil {
		if strings.Contains(strings.ToLower(create), `"jsonpaths"`) {
			return "", fmt.Errorf("无法解析现有 jsonpaths")
		}
		return "", nil
	}
	if match[1] == "" {
		return "", nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(strings.ReplaceAll(match[1], `\"`, `"`)), &paths); err != nil {
		return "", fmt.Errorf("现有 jsonpaths 不是有效的路径数组")
	}
	if len(paths) == 0 {
		return "", nil
	}
	b, _ := json.Marshal(paths)
	return string(b), nil
}

// jsonpaths bind to input columns by position. An assignment named payload
// does not make it a valid input for get_json_string(payload, ...).
func mappingFormat(in AlterRLInput, paths string, parts []string) (TaskMessageFormat, error) {
	f := TaskMessageFormat{Mode: in.Mode, SchemaMode: in.SchemaMode, Source: defaultStr(in.SchemaSource, "任务配置")}
	var inputs []string
	for _, part := range parts {
		if !strings.Contains(part, "=") {
			inputs = append(inputs, strings.ToLower(strings.Trim(strings.TrimSpace(part), "`")))
		}
	}
	actual := defaultStr(paths, "空")
	problem := func(reason string) (TaskMessageFormat, error) {
		return f, fmt.Errorf("父任务 %s（%s / %s，%s），实际 jsonpaths=%s：%s", defaultStr(in.ParentID, in.SourceDB), defaultStr(f.Mode, "未知模式"), defaultStr(f.SchemaMode, "未知格式"), f.Source, actual, reason)
	}
	if f.SchemaMode == "" {
		switch paths {
		case payloadPaths:
			f.SchemaMode = "with_schema"
		case envelopePaths:
			f.SchemaMode = "without_schema"
		case "":
			if !slices.Contains(inputs, "__deleted") && !(slices.Contains(inputs, "__source_db") && slices.Contains(inputs, "__source_table")) {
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
		switch paths {
		case envelopePaths:
			f.Mode = ModeBeforeAfter
		case "":
			f.Mode = ModeAfterOnly
		default:
			return problem("仅凭 $.payload 无法区分 after_only 与 before_after，请核对 Debezium 模式")
		}
	}
	if f.Mode != ModeAfterOnly && f.Mode != ModeBeforeAfter {
		return problem("不支持的 Debezium 模式")
	}
	want := ""
	if f.SchemaMode == "with_schema" {
		want = payloadPaths
	} else if f.Mode == ModeBeforeAfter {
		want = envelopePaths
	}
	if paths != want {
		return problem("预期 jsonpaths=" + defaultStr(want, "空") + "，请核对消息格式和作业路径")
	}
	switch paths {
	case "":
		if len(inputs) == 0 || slices.Equal(inputs, []string{"payload"}) || slices.Equal(inputs, []string{"payload", "source_data"}) {
			return problem("无法确认扁平输入列，请核对 COLUMNS")
		}
	case payloadPaths:
		if len(inputs) != 1 || inputs[0] != "payload" {
			return problem("预期输入列为 payload，请核对 COLUMNS")
		}
	case envelopePaths:
		if !slices.Equal(inputs, []string{"payload", "source_data"}) {
			return problem("预期输入列依次为 payload、source_data，请核对 COLUMNS")
		}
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
