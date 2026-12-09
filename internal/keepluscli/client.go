package keepluscli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client 是命令行和平台内代码共用的调用接口。
// 实现只组 PAT 请求并解析结果，授权与白名单仍由平台判断。
type Client interface {
	Catalog(ctx context.Context) (Catalog, error)
	Instances(ctx context.Context, engine string) ([]Instance, error)
	Tables(ctx context.Context, databaseID string) ([]string, error)
	Query(ctx context.Context, databaseID, sql string) (Result, error)
	Redis(ctx context.Context, instanceID, dbName, command string) (Result, error)
	KafkaTopics(ctx context.Context, instanceID string) (Result, error)
	KafkaMessages(ctx context.Context, instanceID, topic string, limit int) (Result, error)
}

// Catalog 是当前用户可见的 SQL 库和实例摘要。
type Catalog struct {
	Databases []Database `json:"databases"`
	Instances []Instance `json:"instances"`
}

// Database 是查询目录里的已登记库，不含账号。
type Database struct {
	ID         string   `json:"id"`
	DBName     string   `json:"db_name"`
	InstanceID string   `json:"instance_id"`
	Domains    []string `json:"domains"`
}

// Instance 是目录里的实例摘要，不含主机、账号和密码。
type Instance struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	DBType string `json:"db_type"`
	IDC    string `json:"idc"`
}

// Result 是一次查询的表格。Raw 是接口原文，供 --json 输出。
type Result struct {
	Columns []string
	Rows    [][]string
	Sets    []Result
	Raw     json.RawMessage
}

// APIError 是平台返回的失败。
type APIError struct {
	Status  int
	Message string
	Code    string
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	msg := strings.TrimSpace(e.Message)
	code := strings.TrimSpace(e.Code)
	switch {
	case msg != "" && code != "":
		return msg + "（" + code + "）"
	case msg != "":
		return msg
	case code != "":
		return code
	default:
		return fmt.Sprintf("请求失败（%d）", e.Status)
	}
}

// HTTP 用个人访问令牌调用平台白名单。
type HTTP struct {
	Base   string
	Token  string
	Client *http.Client
}

// NewHTTP 创建 CLI 通道客户端。url 可以是平台根地址或已经带 /api/v1。
func NewHTTP(rawURL, token string) (*HTTP, error) {
	base, err := apiRoot(rawURL)
	if err != nil {
		return nil, err
	}
	return &HTTP{
		Base:  base,
		Token: strings.TrimSpace(token),
		Client: &http.Client{
			Timeout: 70 * time.Second,
		},
	}, nil
}

func apiRoot(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", fmt.Errorf("未配置平台地址，请先执行 keeplus auth login")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("平台地址无效")
	}
	if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/api/v1") {
		u.Path = strings.TrimRight(u.Path, "/")
		u.RawQuery = ""
		u.Fragment = ""
		return u.String(), nil
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func (h *HTTP) Catalog(ctx context.Context) (Catalog, error) {
	raw, err := h.do(ctx, http.MethodGet, "/query/catalog", nil)
	if err != nil {
		return Catalog{}, err
	}
	cat, err := decodeCatalog(raw)
	if err != nil {
		return Catalog{}, err
	}
	return cat, nil
}

func (h *HTTP) Instances(ctx context.Context, engine string) ([]Instance, error) {
	engine = strings.ToLower(strings.TrimSpace(engine))
	raw, err := h.do(ctx, http.MethodGet, "/query/catalog?engine="+url.QueryEscape(engine), nil)
	if err != nil {
		return nil, err
	}
	cat, err := decodeCatalog(raw)
	if err != nil {
		return nil, err
	}
	if cat.Instances == nil {
		cat.Instances = []Instance{}
	}
	return cat.Instances, nil
}

func (h *HTTP) Tables(ctx context.Context, databaseID string) ([]string, error) {
	raw, err := h.do(ctx, http.MethodGet, "/databases/"+url.PathEscape(databaseID)+"/tables", nil)
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, err
	}
	if wrap.Data == nil {
		wrap.Data = []string{}
	}
	return wrap.Data, nil
}

// Compare 创建结构对比并等到结束。withSQL 为真时附上修复 SQL，不执行。
func (h *HTTP) Compare(ctx context.Context, body map[string]any, withSQL bool) (string, error) {
	raw, err := h.do(ctx, http.MethodPost, "/query/schema-compare", body)
	if err != nil {
		return "", err
	}
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		return "", err
	}
	if strings.TrimSpace(created.Data.ID) == "" {
		return "", fmt.Errorf("对比任务没有返回任务号")
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		raw, err = h.do(ctx, http.MethodGet, "/query/schema-compare/"+url.PathEscape(created.Data.ID), nil)
		if err != nil {
			return "", err
		}
		var got struct {
			Data struct {
				Status       string         `json:"status"`
				ErrorMessage string         `json:"error_message"`
				FixSQL       string         `json:"fix_sql"`
				Summary      map[string]any `json:"summary"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			return "", err
		}
		switch got.Data.Status {
		case "completed":
			return formatCompareOutput(got.Data.Summary, got.Data.FixSQL, withSQL), nil
		case "failed":
			msg := strings.TrimSpace(got.Data.ErrorMessage)
			if msg == "" {
				msg = "对比失败"
			}
			return "", fmt.Errorf("%s", msg)
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			msg := "对比超时"
			if got.Data.ErrorMessage != "" {
				msg = got.Data.ErrorMessage
			}
			return "", fmt.Errorf("%s", msg)
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", fmt.Errorf("对比超时")
		case <-timer.C:
		}
	}
}

func formatCompareOutput(summary map[string]any, fixSQL string, withSQL bool) string {
	text := ""
	if summary != nil {
		if v, ok := summary["text"].(string); ok {
			text = strings.TrimSpace(v)
		}
	}
	if text == "" {
		text = "对比完成"
	}
	if !withSQL {
		return text
	}
	fixSQL = strings.TrimSpace(fixSQL)
	if fixSQL == "" {
		return text
	}
	return text + "\n" + fixSQL
}

func (h *HTTP) Query(ctx context.Context, databaseID, sql string) (Result, error) {
	body := map[string]string{"database_id": databaseID, "sql": sql}
	raw, err := h.do(ctx, http.MethodPost, "/query", body)
	if err != nil {
		return Result{}, err
	}
	return decodeQuery(raw)
}

func (h *HTTP) Redis(ctx context.Context, instanceID, dbName, command string) (Result, error) {
	body := map[string]string{"command": command, "db_name": dbName}
	raw, err := h.do(ctx, http.MethodPost, "/instances/"+url.PathEscape(instanceID)+"/redis/execute", body)
	if err != nil {
		return Result{}, err
	}
	return decodeTable(raw)
}

func (h *HTTP) KafkaTopics(ctx context.Context, instanceID string) (Result, error) {
	raw, err := h.do(ctx, http.MethodGet, "/instances/"+url.PathEscape(instanceID)+"/kafka/topics?lite=1", nil)
	if err != nil {
		return Result{}, err
	}
	return decodeKafkaTopics(raw)
}

func (h *HTTP) KafkaMessages(ctx context.Context, instanceID, topic string, limit int) (Result, error) {
	if limit <= 0 {
		limit = 20
	}
	path := fmt.Sprintf("/instances/%s/kafka/topics/%s/messages?limit=%d", url.PathEscape(instanceID), url.PathEscape(topic), limit)
	raw, err := h.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return Result{}, err
	}
	return decodeKafkaMessages(raw)
}

func (h *HTTP) do(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	if strings.TrimSpace(h.Token) == "" {
		return nil, fmt.Errorf("未配置访问令牌，请先执行 keeplus auth login")
	}
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.Base+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	req.Header.Set("X-Client-Type", "cli")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := h.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		msg, code := messageOf(payload)
		return nil, &APIError{Status: resp.StatusCode, Message: msg, Code: code}
	}
	return json.RawMessage(payload), nil
}

func messageOf(payload []byte) (string, string) {
	var wrap struct {
		Message           string `json:"message"`
		DiagnosticMessage string `json:"diagnostic_message"`
		Code              string `json:"code"`
	}
	if json.Unmarshal(payload, &wrap) == nil && (wrap.Message != "" || wrap.DiagnosticMessage != "" || wrap.Code != "") {
		msg := strings.TrimSpace(wrap.Message)
		if msg == "" {
			msg = strings.TrimSpace(wrap.DiagnosticMessage)
		}
		return msg, strings.TrimSpace(wrap.Code)
	}
	text := strings.TrimSpace(string(payload))
	if text == "" {
		return "请求失败", ""
	}
	return text, ""
}

func decodeCatalog(raw json.RawMessage) (Catalog, error) {
	var wrap struct {
		Data Catalog `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return Catalog{}, err
	}
	if wrap.Data.Databases == nil {
		wrap.Data.Databases = []Database{}
	}
	if wrap.Data.Instances == nil {
		wrap.Data.Instances = []Instance{}
	}
	return wrap.Data, nil
}

func decodeQuery(raw json.RawMessage) (Result, error) {
	primary, err := decodeTable(raw)
	if err != nil {
		return Result{}, err
	}
	var extra struct {
		Results []json.RawMessage `json:"results"`
	}
	_ = json.Unmarshal(raw, &extra)
	for _, item := range extra.Results {
		set, err := tableFrom(item)
		if err != nil {
			return Result{}, err
		}
		primary.Sets = append(primary.Sets, set)
	}
	primary.Raw = raw
	return primary, nil
}

func decodeTable(raw json.RawMessage) (Result, error) {
	set, err := tableFrom(raw)
	if err != nil {
		return Result{}, err
	}
	set.Raw = raw
	return set, nil
}

func tableFrom(raw json.RawMessage) (Result, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return Result{}, err
	}
	body := raw
	if data, ok := probe["data"]; ok && len(data) > 0 && data[0] == '{' {
		body = data
	}
	var grid struct {
		Columns []string `json:"columns"`
		Rows    [][]any  `json:"rows"`
	}
	if err := json.Unmarshal(body, &grid); err != nil {
		return Result{}, err
	}
	rows := make([][]string, 0, len(grid.Rows))
	for _, row := range grid.Rows {
		line := make([]string, len(row))
		for i, cell := range row {
			line[i] = cellString(cell)
		}
		rows = append(rows, line)
	}
	if grid.Columns == nil {
		grid.Columns = []string{}
	}
	return Result{Columns: grid.Columns, Rows: rows}, nil
}

func decodeKafkaTopics(raw json.RawMessage) (Result, error) {
	var wrap struct {
		Data []struct {
			Name           string `json:"name"`
			PartitionCount int    `json:"partition_count"`
			MessageCount   int64  `json:"message_count"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return Result{}, err
	}
	rows := make([][]string, 0, len(wrap.Data))
	for _, t := range wrap.Data {
		rows = append(rows, []string{t.Name, fmt.Sprint(t.PartitionCount), fmt.Sprint(t.MessageCount)})
	}
	return Result{
		Columns: []string{"name", "partitions", "messages"},
		Rows:    rows,
		Raw:     raw,
	}, nil
}

func decodeKafkaMessages(raw json.RawMessage) (Result, error) {
	var wrap struct {
		Data []struct {
			Key       string `json:"key"`
			Value     string `json:"value"`
			Partition int    `json:"partition"`
			Offset    int64  `json:"offset"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return Result{}, err
	}
	rows := make([][]string, 0, len(wrap.Data))
	for _, m := range wrap.Data {
		rows = append(rows, []string{m.Key, fmt.Sprint(m.Partition), fmt.Sprint(m.Offset), m.Value})
	}
	return Result{
		Columns: []string{"key", "partition", "offset", "value"},
		Rows:    rows,
		Raw:     raw,
	}, nil
}

func cellString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
