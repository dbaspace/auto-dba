package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// dmlPingForCheck 仅测试注入。生产为 nil，改为打开目标库。
var dmlPingForCheck func(instanceID, dbName, dialDomain string) error

type dmlTarget struct {
	InstanceID string
	Domain     string
	DBName     string
}

// dmlSelection 从 need_rollback 取出数据源和库名。没有列表时回退到主实例和主库。
// 多个数据源和多个库不能同时出现。
func dmlSelection(needRollback, fallbackID, fallbackDomain, fallbackDB string) (sources []ddlCheckSource, dbs []string, msg string) {
	var extra struct {
		Domain      string           `json:"domain"`
		DataSources []ddlCheckSource `json:"data_sources"`
		DBNames     []string         `json:"db_names"`
	}
	if raw := strings.TrimSpace(needRollback); raw != "" {
		_ = json.Unmarshal([]byte(raw), &extra)
	}
	sources = uniqueDDLSources(extra.DataSources)
	if len(sources) == 0 {
		id := strings.TrimSpace(fallbackID)
		if id != "" {
			domain := strings.TrimSpace(fallbackDomain)
			if domain == "" {
				domain = strings.TrimSpace(extra.Domain)
			}
			sources = []ddlCheckSource{{InstanceID: id, Domain: domain}}
		}
	}
	dbs = uniqueTrimmedIDs(extra.DBNames)
	if len(dbs) == 0 {
		if db := strings.TrimSpace(fallbackDB); db != "" {
			dbs = []string{db}
		}
	}
	if len(sources) == 0 || len(dbs) == 0 {
		return nil, nil, "请选择数据源和数据库"
	}
	if len(sources) > 1 && len(dbs) > 1 {
		return nil, nil, "多个数据源时只能选择一个库"
	}
	return sources, dbs, ""
}

func dmlTargetsOf(sources []ddlCheckSource, dbs []string) []dmlTarget {
	if len(sources) == 0 || len(dbs) == 0 {
		return nil
	}
	var out []dmlTarget
	if len(sources) > 1 {
		db := dbs[0]
		for _, src := range sources {
			out = append(out, dmlTarget{InstanceID: src.InstanceID, Domain: src.Domain, DBName: db})
		}
		return out
	}
	src := sources[0]
	for _, db := range dbs {
		out = append(out, dmlTarget{InstanceID: src.InstanceID, Domain: src.Domain, DBName: db})
	}
	return out
}

func dmlTargetsFromIssue(it *store.Issue) ([]dmlTarget, string) {
	if it == nil {
		return nil, "工单不存在"
	}
	sources, dbs, msg := dmlSelection(it.NeedRollback, it.InstanceID, it.Domain, it.DBName)
	if msg != "" {
		return nil, msg
	}
	return dmlTargetsOf(sources, dbs), ""
}

func dmlCheckReqFromSubmit(req ticketSubmitReq) ticketCheckReq {
	sources, dbs, _ := dmlSelection(req.NeedRollback, req.InstanceID, req.Domain, req.DBName)
	return ticketCheckReq{
		SQLContent:  req.SQLContent,
		Type:        req.Type,
		DBType:      req.DBType,
		InstanceID:  req.InstanceID,
		Domain:      req.Domain,
		DBName:      req.DBName,
		DataSources: sources,
		DBNames:     dbs,
	}
}

// dmlSerialDepth 同一实例上要串行的库数。多个实例各一个库时深度是 1。
func dmlSerialDepth(needRollback, fallbackID, fallbackDB string) int {
	sources, dbs, msg := dmlSelection(needRollback, fallbackID, "", fallbackDB)
	if msg != "" || len(sources) != 1 {
		return 1
	}
	if len(dbs) < 1 {
		return 1
	}
	return len(dbs)
}

func (h *TicketHandler) reviewerCoversTargets(reviewer string, targets []dmlTarget) string {
	reviewer = strings.TrimSpace(reviewer)
	if reviewer == "" || h == nil {
		return ""
	}
	lists := make([][]string, 0, len(targets))
	for _, t := range targets {
		lists = append(lists, h.resolveApprovers(t.InstanceID, t.DBName))
	}
	return reviewerAllowedByUnion(reviewer, lists)
}

func (h *TicketHandler) checkDMLRequest(req ticketCheckReq) sqlcheck.Result {
	sources := uniqueDDLSources(req.DataSources)
	if len(sources) == 0 && strings.TrimSpace(req.InstanceID) != "" {
		sources = []ddlCheckSource{{InstanceID: strings.TrimSpace(req.InstanceID), Domain: strings.TrimSpace(req.Domain)}}
	}
	dbs := uniqueTrimmedIDs(req.DBNames)
	if len(dbs) == 0 && strings.TrimSpace(req.DBName) != "" {
		dbs = []string{strings.TrimSpace(req.DBName)}
	}
	if len(sources) > 1 && len(dbs) > 1 {
		return dmlCheckReject("多个数据源时只能选择一个库", req.SQLContent)
	}
	if len(sources) <= 1 && len(dbs) <= 1 {
		id, domain, db := req.InstanceID, req.Domain, req.DBName
		if len(sources) == 1 {
			id = sources[0].InstanceID
			domain = sources[0].Domain
		}
		if len(dbs) == 1 {
			db = dbs[0]
		}
		return h.checkTicketSQL(req.SQLContent, req.Type, req.DBType, id, db, false, domain)
	}
	if len(sources) == 0 || len(dbs) == 0 {
		return dmlCheckReject("请选择数据源和数据库", req.SQLContent)
	}
	targets := dmlTargetsOf(sources, dbs)
	first := targets[0]
	base := h.checkTicketSQL(req.SQLContent, store.IssueTypeDML, req.DBType, first.InstanceID, first.DBName, true, first.Domain)
	extras := h.confirmDMLTargets(req.SQLContent, req.DBType, base, targets)
	if len(extras) == 0 {
		return base
	}
	base.OK = false
	for _, row := range extras {
		base.Statements = append(base.Statements, row)
		base.Errors = append(base.Errors, map[string]any{"message": row.Message, "sql": row.SQL})
	}
	return base
}

func dmlCheckReject(msg, sqlText string) sqlcheck.Result {
	return sqlcheck.Result{
		OK: false,
		Statements: []sqlcheck.StatementRow{{
			Stage: "database", ErrorLevel: "ERROR", Message: msg, SQL: sqlText,
		}},
		Errors: []map[string]any{{"message": msg, "sql": sqlText}},
	}
}

func (h *TicketHandler) confirmDMLTargets(sqlContent, dbType string, base sqlcheck.Result, targets []dmlTarget) []sqlcheck.StatementRow {
	if len(targets) == 0 {
		return nil
	}
	extras := make([][]sqlcheck.StatementRow, len(targets))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, target dmlTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			extras[i] = h.confirmOneDMLTarget(sqlContent, dbType, base, target)
		}(i, target)
	}
	wg.Wait()
	var out []sqlcheck.StatementRow
	for _, rows := range extras {
		out = append(out, rows...)
	}
	return out
}

func (h *TicketHandler) confirmOneDMLTarget(sqlContent, dbType string, base sqlcheck.Result, target dmlTarget) []sqlcheck.StatementRow {
	label := h.dmlTargetLabel(target)
	if err := h.pingDMLDatabase(target); err != nil {
		msg := label + " 无法打开：" + err.Error()
		if dmlDatabaseMissing(err) {
			msg = label + " 不存在"
		}
		return []sqlcheck.StatementRow{{
			Stage: "database", ErrorLevel: "ERROR", Message: msg, SQL: sqlContent,
		}}
	}
	engine := ""
	if h != nil {
		engine = h.resolveReviewEngine(dbType, target.InstanceID)
	} else {
		engine = store.NormalizeReviewEngine(dbType)
	}
	if engine == "mysql" && h != nil && h.Store != nil {
		out, used := h.checkViaGoInception(sqlContent, target.InstanceID, target.DBName, target.Domain)
		if used {
			return dmlInceptionErrors(out, label)
		}
	}
	if engine == "postgres" || engine == "starrocks" {
		probed := h.confirmDMLTables(cloneCheckResult(base), sqlContent, target.InstanceID, target.DBName, target.Domain, engine)
		return dmlAddedErrors(base, probed, label)
	}
	return nil
}

func (h *TicketHandler) pingDMLDatabase(target dmlTarget) error {
	if dmlPingForCheck != nil {
		return dmlPingForCheck(target.InstanceID, target.DBName, target.Domain)
	}
	if h == nil || h.Store == nil {
		return fmt.Errorf("无法确认库是否存在")
	}
	inst, err := h.Store.GetInstance(target.InstanceID)
	if err != nil || inst == nil {
		return fmt.Errorf("实例不存在")
	}
	t, err := h.execTarget(inst, target.DBName, target.Domain)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	return ticketexec.PingTarget(ctx, t)
}

func (h *TicketHandler) dmlTargetLabel(target dmlTarget) string {
	name := strings.TrimSpace(target.InstanceID)
	if h != nil && h.Store != nil {
		if inst, err := h.Store.GetInstance(target.InstanceID); err == nil && inst != nil && strings.TrimSpace(inst.Name) != "" {
			name = strings.TrimSpace(inst.Name)
		}
	}
	return formatDMLTargetLabel(name, target.Domain, target.DBName)
}

func formatDMLTargetLabel(name, domain, db string) string {
	name = strings.TrimSpace(name)
	domain = strings.TrimSpace(domain)
	db = strings.TrimSpace(db)
	where := name
	if domain != "" && !strings.EqualFold(domain, name) {
		if where != "" {
			where = where + "（" + domain + "）"
		} else {
			where = domain
		}
	}
	if where == "" {
		where = "目标"
	}
	if db == "" {
		return where
	}
	return where + " / " + db
}

func dmlDatabaseMissing(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	if strings.Contains(m, "relation") {
		return false
	}
	if strings.Contains(m, "3d000") || strings.Contains(m, "unknown database") {
		return strings.Contains(m, "database")
	}
	if strings.Contains(m, "1049") && strings.Contains(m, "database") {
		return true
	}
	return strings.Contains(m, "database") && (strings.Contains(m, "does not exist") || strings.Contains(m, "doesn't exist"))
}

func cloneCheckResult(in sqlcheck.Result) sqlcheck.Result {
	out := in
	out.Statements = append([]sqlcheck.StatementRow(nil), in.Statements...)
	out.Errors = nil
	out.Warns = nil
	return out
}

func dmlAddedErrors(before, after sqlcheck.Result, label string) []sqlcheck.StatementRow {
	var rows []sqlcheck.StatementRow
	for i := range after.Statements {
		row := after.Statements[i]
		if !strings.EqualFold(row.ErrorLevel, "ERROR") {
			continue
		}
		if i < len(before.Statements) {
			prev := before.Statements[i]
			if strings.EqualFold(prev.ErrorLevel, "ERROR") && prev.Message == row.Message {
				continue
			}
		}
		row.Message = prefixDMLLabel(label, row.Message)
		rows = append(rows, row)
	}
	return rows
}

func dmlInceptionErrors(res sqlcheck.Result, label string) []sqlcheck.StatementRow {
	if res.OK {
		return nil
	}
	var texts []string
	for _, row := range res.Statements {
		if strings.TrimSpace(row.Message) != "" {
			texts = append(texts, row.Message)
		}
	}
	if dmlDatabaseMissing(errors.New(strings.Join(texts, "\n"))) {
		return []sqlcheck.StatementRow{{
			Stage: "database", ErrorLevel: "ERROR", Message: label + " 不存在", SQL: firstCheckSQL(res),
		}}
	}
	var rows []sqlcheck.StatementRow
	for _, row := range res.Statements {
		if !strings.EqualFold(row.ErrorLevel, "ERROR") {
			continue
		}
		row.Message = prefixDMLLabel(label, row.Message)
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		rows = append(rows, sqlcheck.StatementRow{
			Stage: "goInception", ErrorLevel: "ERROR", Message: label + "：审核未通过",
		})
	}
	return rows
}

func firstCheckSQL(res sqlcheck.Result) string {
	for _, row := range res.Statements {
		if strings.TrimSpace(row.SQL) != "" {
			return row.SQL
		}
	}
	return ""
}

func prefixDMLLabel(label, msg string) string {
	label = strings.TrimSpace(label)
	msg = strings.TrimSpace(msg)
	if label == "" {
		return msg
	}
	if msg == "" {
		return label
	}
	if strings.Contains(msg, label) {
		return msg
	}
	return label + "：" + msg
}

// dmlHaltInstance 本库没有成功时，同一实例上还没开始的库不再执行。
func dmlHaltInstance(ok bool) bool {
	return !ok
}
