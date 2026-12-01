package handler

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

type ddlCheckSource struct {
	InstanceID string `json:"instance_id"`
	Domain     string `json:"domain"`
}

// srDDLTableProbe 测试注入。生产为 nil，改为按执行路径 EXPLAIN。
var srDDLTableProbe func(instanceID, dbName, domain string, tables []sqlcheck.DDLObject) (missing []string, err error)

// confirmStarRocksDDLTables 在静态规则之后，按每个选中实例核对要改的表是否存在。
func (h *TicketHandler) confirmStarRocksDDLTables(res sqlcheck.Result, issueType, dbType, sqlContent, dbName, instanceID string, skip bool, sources []ddlCheckSource) sqlcheck.Result {
	if skip || res.ConstraintCheckSkipped || !strings.EqualFold(strings.TrimSpace(issueType), store.IssueTypeDDL) {
		return res
	}
	if h.resolveReviewEngine(dbType, instanceID) != "starrocks" {
		return res
	}
	tables, rejects := sqlcheck.DDLObjectsToConfirm(sqlContent, dbName)
	for _, msg := range rejects {
		res = appendCheckError(res, msg, sqlContent)
	}
	if len(tables) == 0 {
		return res
	}
	sources = uniqueDDLSources(sources)
	if len(sources) == 0 {
		return appendCheckError(res, "无法确认表是否存在", sqlContent)
	}
	type one struct {
		msgs []string
	}
	out := make([]one, len(sources))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, src ddlCheckSource) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i].msgs = h.srDDLSourceMessages(src, dbName, tables)
		}(i, src)
	}
	wg.Wait()
	for _, item := range out {
		for _, msg := range item.msgs {
			res = appendCheckError(res, msg, sqlContent)
		}
	}
	return res
}

func (h *TicketHandler) srDDLSourceMessages(src ddlCheckSource, dbName string, tables []sqlcheck.DDLObject) []string {
	label := h.ddlSourceLabel(src.InstanceID, src.Domain, dbName)
	probe := srDDLTableProbe
	if probe == nil {
		probe = h.probeSRDDLTables
	}
	missing, err := probe(src.InstanceID, dbName, src.Domain, tables)
	if err != nil {
		return []string{explainBlockMessage(err) + "：" + label}
	}
	var msgs []string
	for _, table := range missing {
		table = strings.TrimSpace(table)
		if table == "" {
			continue
		}
		msgs = append(msgs, label+"不存在表 "+table)
	}
	return msgs
}

func (h *TicketHandler) probeSRDDLTables(instanceID, dbName, domain string, tables []sqlcheck.DDLObject) ([]string, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	var b strings.Builder
	for _, table := range tables {
		fmt.Fprintf(&b, "SELECT 1 FROM %s WHERE 1=0;\n", quoteSRTable(dbName, table.Table))
	}
	hits, err := h.probeDMLTables(b.String(), instanceID, dbName, domain)
	if err != nil {
		return nil, err
	}
	var missing []string
	var other string
	n := len(hits)
	if n > len(tables) {
		n = len(tables)
	}
	for i := 0; i < n; i++ {
		text := strings.TrimSpace(hits[i].ErrText)
		if text == "" {
			continue
		}
		if ticketexec.IsMissingRelation(text) {
			missing = append(missing, tables[i].Table)
			continue
		}
		if other == "" {
			other = text
		}
	}
	if other != "" {
		return missing, fmt.Errorf("%s", other)
	}
	return missing, nil
}

func (h *TicketHandler) ddlSourceLabel(instanceID, domain, dbName string) string {
	name := strings.TrimSpace(instanceID)
	if h != nil && h.Store != nil {
		if inst, err := h.Store.GetInstance(instanceID); err == nil && inst != nil && strings.TrimSpace(inst.Name) != "" {
			name = strings.TrimSpace(inst.Name)
		}
	}
	if name == "" {
		name = "实例"
	}
	if domain = strings.TrimSpace(domain); domain != "" {
		return fmt.Sprintf("实例 %s / %s（%s）", name, dbName, domain)
	}
	return fmt.Sprintf("实例 %s / %s", name, dbName)
}

func quoteSRTable(dbName, table string) string {
	return quoteSRIdent(dbName) + "." + quoteSRIdent(table)
}

func quoteSRIdent(name string) string {
	return "`" + strings.ReplaceAll(strings.TrimSpace(name), "`", "``") + "`"
}

func appendCheckError(res sqlcheck.Result, msg, sqlText string) sqlcheck.Result {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return res
	}
	res.OK = false
	res.Statements = append(res.Statements, sqlcheck.StatementRow{
		Stage: "table", ErrorLevel: "ERROR", Message: msg, SQL: sqlText,
	})
	res.Errors = append(res.Errors, map[string]any{"message": msg, "sql": sqlText})
	return res
}

func uniqueDDLSources(sources []ddlCheckSource) []ddlCheckSource {
	seen := map[string]struct{}{}
	var out []ddlCheckSource
	for _, src := range sources {
		id := strings.TrimSpace(src.InstanceID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		src.InstanceID = id
		src.Domain = strings.TrimSpace(src.Domain)
		out = append(out, src)
	}
	return out
}

func ddlSourcesFromRollback(needRollback, fallbackID, fallbackDomain string) []ddlCheckSource {
	var extra struct {
		Domain      string           `json:"domain"`
		DataSources []ddlCheckSource `json:"data_sources"`
	}
	if raw := strings.TrimSpace(needRollback); raw != "" {
		_ = json.Unmarshal([]byte(raw), &extra)
	}
	if len(extra.DataSources) > 0 {
		return uniqueDDLSources(extra.DataSources)
	}
	id := strings.TrimSpace(fallbackID)
	if id == "" {
		return nil
	}
	domain := strings.TrimSpace(fallbackDomain)
	if domain == "" {
		domain = strings.TrimSpace(extra.Domain)
	}
	return []ddlCheckSource{{InstanceID: id, Domain: domain}}
}
