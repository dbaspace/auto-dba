package bizservice

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

// ImportFailure 是模版里没能写入的一行。
type ImportFailure struct {
	Row     int    `json:"row"`
	Name    string `json:"name,omitempty"`
	Message string `json:"message"`
}

// ImportResult 是一次模版导入的计数。
type ImportResult struct {
	Created int             `json:"created"`
	Skipped int             `json:"skipped"`
	Failed  []ImportFailure `json:"failed"`
}

// ImportItem 是模版里通过校验、可以尝试写入的一行。
type ImportItem struct {
	Row         int
	Name        string
	Code        string
	Owner       string
	Description string
	Status      string
}

// ParseImport 解析 CSV 或 JSON 模版。坏行放进 failed，其余行继续。
func ParseImport(filename, text string) ([]ImportItem, []ImportFailure) {
	body := trimImportBOM(text)
	if strings.TrimSpace(body) == "" {
		return nil, []ImportFailure{{Message: "文件是空的"}}
	}
	if importIsJSON(filename, body) {
		return parseImportJSON(body)
	}
	return parseImportCSV(body)
}

// TakeImports 按已有名称跳过，按已有标识拒绝。文件内重复名称只保留第一条。
func TakeImports(items []ImportItem, names, codes map[string]struct{}) ([]Service, ImportResult) {
	if names == nil {
		names = map[string]struct{}{}
	}
	if codes == nil {
		codes = map[string]struct{}{}
	}
	var create []Service
	var res ImportResult
	seenName := map[string]struct{}{}
	seenCode := map[string]struct{}{}
	for _, it := range items {
		if _, ok := names[it.Name]; ok {
			res.Skipped++
			continue
		}
		if _, ok := seenName[it.Name]; ok {
			res.Skipped++
			continue
		}
		if it.Code != "" {
			if _, ok := codes[it.Code]; ok {
				res.Failed = append(res.Failed, ImportFailure{Row: it.Row, Name: it.Name, Message: "标识已存在"})
				continue
			}
			if _, ok := seenCode[it.Code]; ok {
				res.Failed = append(res.Failed, ImportFailure{Row: it.Row, Name: it.Name, Message: "标识已存在"})
				continue
			}
		}
		seenName[it.Name] = struct{}{}
		if it.Code != "" {
			seenCode[it.Code] = struct{}{}
		}
		create = append(create, Service{
			Name: it.Name, Code: it.Code, Owner: it.Owner,
			Description: it.Description, Status: it.Status,
		})
		res.Created++
	}
	if res.Failed == nil {
		res.Failed = []ImportFailure{}
	}
	return create, res
}

func importIsJSON(filename, body string) bool {
	trim := strings.TrimSpace(body)
	if strings.HasPrefix(trim, "[") || strings.HasPrefix(trim, "{") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".json")
}

func parseImportJSON(body string) ([]ImportItem, []ImportFailure) {
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &raw); err != nil {
		return nil, []ImportFailure{{Message: "JSON 须是对象数组"}}
	}
	var items []ImportItem
	var failed []ImportFailure
	for i, row := range raw {
		n := i + 1
		var obj map[string]any
		if err := json.Unmarshal(row, &obj); err != nil || obj == nil {
			failed = append(failed, ImportFailure{Row: n, Message: "这一行不是对象"})
			continue
		}
		item, msg := importItemFromMap(n, obj)
		if msg != "" {
			failed = append(failed, ImportFailure{Row: n, Name: item.Name, Message: msg})
			continue
		}
		items = append(items, item)
	}
	return items, failed
}

func parseImportCSV(body string) ([]ImportItem, []ImportFailure) {
	r := csv.NewReader(strings.NewReader(body))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return nil, []ImportFailure{{Message: "CSV 没有表头"}}
	}
	col := map[string]int{}
	for i, h := range header {
		key := importHeaderKey(h)
		if key == "" {
			continue
		}
		if _, ok := col[key]; !ok {
			col[key] = i
		}
	}
	if _, ok := col["name"]; !ok {
		return nil, []ImportFailure{{Message: "CSV 需要「名称」列"}}
	}
	var items []ImportItem
	var failed []ImportFailure
	rowNum := 1
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		rowNum++
		if err != nil {
			failed = append(failed, ImportFailure{Row: rowNum, Message: "这一行无法读取"})
			continue
		}
		if csvRowEmpty(rec) {
			continue
		}
		obj := map[string]any{}
		for key, idx := range col {
			if idx >= 0 && idx < len(rec) {
				obj[key] = strings.TrimSpace(rec[idx])
			}
		}
		item, msg := importItemFromMap(rowNum, obj)
		if msg != "" {
			failed = append(failed, ImportFailure{Row: rowNum, Name: item.Name, Message: msg})
			continue
		}
		items = append(items, item)
	}
	return items, failed
}

func importItemFromMap(row int, obj map[string]any) (ImportItem, string) {
	item := ImportItem{
		Row:         row,
		Name:        importString(obj, "name", "名称"),
		Code:        importString(obj, "code", "标识"),
		Owner:       importString(obj, "owner", "负责人"),
		Description: importString(obj, "description", "说明"),
	}
	status, ok := NormalizeImportStatus(importString(obj, "status", "状态"))
	if !ok {
		item.Name = importString(obj, "name", "名称")
		return item, "状态只能是在用或已下线"
	}
	if item.Name == "" {
		return item, "请填写服务名称"
	}
	item.Status = status
	return item, ""
}

// NormalizeImportStatus 把模版里的状态收成 active 或 retired。空值是在用。
func NormalizeImportStatus(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "active", "在用":
		return StatusActive, true
	case "retired", "已下线":
		return StatusRetired, true
	default:
		return "", false
	}
}

func importString(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		v, ok := obj[key]
		if !ok || v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return ""
		}
		return strings.TrimSpace(s)
	}
	return ""
}

func importHeaderKey(h string) string {
	switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))) {
	case "name", "名称":
		return "name"
	case "code", "标识":
		return "code"
	case "owner", "负责人":
		return "owner"
	case "description", "说明":
		return "description"
	case "status", "状态":
		return "status"
	default:
		return ""
	}
}

func csvRowEmpty(rec []string) bool {
	for _, c := range rec {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

func trimImportBOM(s string) string {
	if strings.HasPrefix(s, "\uFEFF") {
		return strings.TrimPrefix(s, "\uFEFF")
	}
	b := []byte(s)
	if bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) {
		rest := b[3:]
		if utf8.Valid(rest) {
			return string(rest)
		}
	}
	return s
}
