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

// dmlBindingsForCheck 仅测试注入。生产为 nil，改为读取已登记库。
var dmlBindingsForCheck func(sources []ddlCheckSource) ([]store.Database, error)

type dmlTarget struct {
	InstanceID string `json:"instance_id"`
	Domain     string `json:"domain"`
	DBName     string `json:"db_name"`
}

// dmlSelection 从 need_rollback 取出数据源和库名。没有列表时回退到主实例和主库。
// 同一实例上的多个地址都保留，执行时再按实例串行。
func dmlSelection(needRollback, fallbackID, fallbackDomain, fallbackDB string) (sources []ddlCheckSource, dbs []string, msg string) {
	var extra struct {
		Domain      string           `json:"domain"`
		DataSources []ddlCheckSource `json:"data_sources"`
		DBNames     []string         `json:"db_names"`
	}
	if raw := strings.TrimSpace(needRollback); raw != "" {
		_ = json.Unmarshal([]byte(raw), &extra)
	}
	sources = uniqueDMLSources(extra.DataSources)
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
	return sources, dbs, ""
}

// uniqueDMLSources 按实例加地址去重。同一实例的第二个地址不能丢掉。
func uniqueDMLSources(sources []ddlCheckSource) []ddlCheckSource {
	seen := map[string]struct{}{}
	var out []ddlCheckSource
	for _, src := range sources {
		id := strings.TrimSpace(src.InstanceID)
		domain := strings.TrimSpace(src.Domain)
		if id == "" {
			continue
		}
		key := id + "\n" + strings.ToLower(domain)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		src.InstanceID = id
		src.Domain = domain
		out = append(out, src)
	}
	return out
}

func dmlTargetsOf(sources []ddlCheckSource, dbs []string) []dmlTarget {
	if len(sources) == 0 || len(dbs) == 0 {
		return nil
	}
	var out []dmlTarget
	for _, src := range sources {
		for _, db := range dbs {
			out = append(out, dmlTarget{InstanceID: src.InstanceID, Domain: src.Domain, DBName: db})
		}
	}
	return out
}

func dmlSavedTargets(needRollback string) []dmlTarget {
	var extra struct {
		Targets []dmlTarget `json:"targets"`
	}
	if raw := strings.TrimSpace(needRollback); raw != "" {
		_ = json.Unmarshal([]byte(raw), &extra)
	}
	var out []dmlTarget
	for _, target := range extra.Targets {
		target.InstanceID = strings.TrimSpace(target.InstanceID)
		target.Domain = strings.TrimSpace(target.Domain)
		target.DBName = strings.TrimSpace(target.DBName)
		if target.InstanceID == "" || target.DBName == "" {
			continue
		}
		out = append(out, target)
	}
	return out
}

func dmlTargetsFromIssue(it *store.Issue) ([]dmlTarget, string) {
	if it == nil {
		return nil, "工单不存在"
	}
	if saved := dmlSavedTargets(it.NeedRollback); len(saved) > 0 {
		return saved, ""
	}
	sources, dbs, msg := dmlSelection(it.NeedRollback, it.InstanceID, it.Domain, it.DBName)
	if msg != "" {
		return nil, msg
	}
	return dmlTargetsOf(sources, dbs), ""
}

func (h *TicketHandler) dmlTargetsForIssue(it *store.Issue) ([]dmlTarget, string) {
	if it == nil {
		return nil, "工单不存在"
	}
	if saved := dmlSavedTargets(it.NeedRollback); len(saved) > 0 {
		return saved, ""
	}
	sources, dbs, msg := dmlSelection(it.NeedRollback, it.InstanceID, it.Domain, it.DBName)
	if msg != "" {
		return nil, msg
	}
	return h.resolveDMLTargets(sources, dbs)
}

func (h *TicketHandler) dmlBindings(sources []ddlCheckSource) (rows []store.Database, known bool, err error) {
	if dmlBindingsForCheck != nil {
		rows, err = dmlBindingsForCheck(sources)
		return rows, true, err
	}
	if h == nil || h.Store == nil {
		return nil, false, nil
	}
	seen := map[string]struct{}{}
	for _, src := range sources {
		id := strings.TrimSpace(src.InstanceID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		list, listErr := h.Store.ListDatabases(id, "")
		if listErr != nil {
			return nil, true, listErr
		}
		rows = append(rows, list...)
	}
	return rows, true, nil
}

func dmlDatabaseHasDomain(db *store.Database, domain string) bool {
	want := strings.ToLower(strings.TrimSpace(domain))
	if want == "" || db == nil {
		return false
	}
	for _, item := range db.Domains {
		if strings.ToLower(strings.TrimSpace(item)) == want {
			return true
		}
	}
	for _, raw := range db.Tags {
		text := strings.TrimSpace(raw)
		index := strings.Index(text, "=")
		if index <= 0 || !strings.EqualFold(strings.TrimSpace(text[:index]), "domain") {
			continue
		}
		if strings.ToLower(strings.TrimSpace(text[index+1:])) == want {
			return true
		}
	}
	return false
}

func dmlSourceHasDatabase(rows []store.Database, source ddlCheckSource, dbName string) bool {
	for i := range rows {
		row := &rows[i]
		if strings.TrimSpace(row.InstanceID) != source.InstanceID || strings.TrimSpace(row.DBName) != dbName {
			continue
		}
		if dmlDatabaseHasDomain(row, source.Domain) {
			return true
		}
	}
	return false
}

func dmlTargetsFromBindings(sources []ddlCheckSource, dbs []string, rows []store.Database) ([]dmlTarget, string) {
	var out []dmlTarget
	for _, src := range sources {
		for _, db := range dbs {
			if !dmlSourceHasDatabase(rows, src, db) {
				continue
			}
			out = append(out, dmlTarget{InstanceID: src.InstanceID, Domain: src.Domain, DBName: db})
		}
	}
	for _, db := range dbs {
		found := false
		for _, target := range out {
			if target.DBName == db {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Sprintf("库 %s 没有登记在所选数据源上", db)
		}
	}
	for _, src := range sources {
		found := false
		for _, target := range out {
			if target.InstanceID == src.InstanceID && strings.EqualFold(target.Domain, src.Domain) {
				found = true
				break
			}
		}
		if !found {
			label := strings.TrimSpace(src.Domain)
			if label == "" {
				label = src.InstanceID
			}
			return nil, fmt.Sprintf("%s 没有选中任何已登记的库", label)
		}
	}
	return out, ""
}

func (h *TicketHandler) resolveDMLTargets(sources []ddlCheckSource, dbs []string) ([]dmlTarget, string) {
	if len(sources) == 0 || len(dbs) == 0 {
		return nil, "请选择数据源和数据库"
	}
	if len(sources) == 1 {
		return dmlTargetsOf(sources, dbs), ""
	}
	rows, known, err := h.dmlBindings(sources)
	if err != nil {
		return nil, err.Error()
	}
	if !known {
		return dmlTargetsOf(sources, dbs), ""
	}
	return dmlTargetsFromBindings(sources, dbs, rows)
}

func stripDMLTargets(needRollback string) string {
	extra := map[string]any{}
	raw := strings.TrimSpace(needRollback)
	if raw == "" {
		return needRollback
	}
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		return needRollback
	}
	delete(extra, "targets")
	body, err := json.Marshal(extra)
	if err != nil {
		return needRollback
	}
	return string(body)
}

func stampDMLTargets(needRollback string, targets []dmlTarget) string {
	extra := map[string]any{}
	if raw := strings.TrimSpace(needRollback); raw != "" {
		_ = json.Unmarshal([]byte(raw), &extra)
	}
	list := make([]map[string]string, 0, len(targets))
	for _, target := range targets {
		list = append(list, map[string]string{
			"instance_id": target.InstanceID,
			"domain":      target.Domain,
			"db_name":     target.DBName,
		})
	}
	extra["targets"] = list
	if len(targets) > 0 {
		extra["domain"] = targets[0].Domain
	}
	body, err := json.Marshal(extra)
	if err != nil {
		return needRollback
	}
	return string(body)
}

func dmlSerialDepthOf(targets []dmlTarget) int {
	counts := map[string]int{}
	max := 1
	for _, target := range targets {
		counts[target.InstanceID]++
		if counts[target.InstanceID] > max {
			max = counts[target.InstanceID]
		}
	}
	return max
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

// dmlSerialDepth 同一实例队列上的目标数。已保存目标按实例取最长队列；旧工单仍按库名个数。
func dmlSerialDepth(needRollback, fallbackID, fallbackDB string) int {
	if saved := dmlSavedTargets(needRollback); len(saved) > 0 {
		return dmlSerialDepthOf(saved)
	}
	_, dbs, msg := dmlSelection(needRollback, fallbackID, "", fallbackDB)
	if msg != "" || len(dbs) < 1 {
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

func dmlCheckSourcesAndDBs(req ticketCheckReq) (sources []ddlCheckSource, dbs []string) {
	sources = uniqueDMLSources(req.DataSources)
	if len(sources) == 0 && strings.TrimSpace(req.InstanceID) != "" {
		sources = []ddlCheckSource{{InstanceID: strings.TrimSpace(req.InstanceID), Domain: strings.TrimSpace(req.Domain)}}
	}
	dbs = uniqueTrimmedIDs(req.DBNames)
	if len(dbs) == 0 && strings.TrimSpace(req.DBName) != "" {
		dbs = []string{strings.TrimSpace(req.DBName)}
	}
	return sources, dbs
}

// dmlCheckIsMulti 多个地址或多个库。这种提交不再逐库连线。
func dmlCheckIsMulti(req ticketCheckReq) bool {
	sources, dbs := dmlCheckSourcesAndDBs(req)
	return len(sources) > 1 || len(dbs) > 1
}

func (h *TicketHandler) checkDMLRequest(req ticketCheckReq) sqlcheck.Result {
	return h.checkDMLRequestFor(req, "", "")
}

func (h *TicketHandler) checkDMLRequestFor(req ticketCheckReq, tenantID, userID string) sqlcheck.Result {
	sources, dbs := dmlCheckSourcesAndDBs(req)
	if len(sources) <= 1 && len(dbs) <= 1 {
		id, domain, db := req.InstanceID, req.Domain, req.DBName
		if len(sources) == 1 {
			id = sources[0].InstanceID
			domain = sources[0].Domain
		}
		if len(dbs) == 1 {
			db = dbs[0]
		}
		if rows := h.dmlRegistrationRows(tenantID, userID, []dmlTarget{{InstanceID: id, Domain: domain, DBName: db}}, req.SQLContent); len(rows) > 0 {
			return dmlRowsResult(rows)
		}
		return h.checkTicketSQL(req.SQLContent, req.Type, req.DBType, id, db, false, domain)
	}
	if len(sources) == 0 || len(dbs) == 0 {
		return dmlCheckReject("请选择数据源和数据库", req.SQLContent)
	}
	targets, msg := h.resolveDMLTargets(sources, dbs)
	if msg != "" {
		return dmlCheckReject(msg, req.SQLContent)
	}
	if len(targets) == 0 {
		return dmlCheckReject("请选择数据源和数据库", req.SQLContent)
	}
	if rows := h.dmlRegistrationRows(tenantID, userID, targets, req.SQLContent); len(rows) > 0 {
		return dmlRowsResult(rows)
	}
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

// checkDMLStatic 多目标提交只做一次静态规则，不 ping，也不逐库 EXPLAIN。
func (h *TicketHandler) checkDMLStatic(req ticketCheckReq) sqlcheck.Result {
	sources, dbs := dmlCheckSourcesAndDBs(req)
	id, domain, db := req.InstanceID, req.Domain, req.DBName
	if len(sources) > 0 {
		id = sources[0].InstanceID
		domain = sources[0].Domain
	}
	if len(dbs) > 0 {
		db = dbs[0]
	}
	return h.checkTicketSQL(req.SQLContent, store.IssueTypeDML, req.DBType, id, db, true, domain)
}

func (h *TicketHandler) dmlRegistrationRows(tenantID, userID string, targets []dmlTarget, sqlText string) []sqlcheck.StatementRow {
	if strings.TrimSpace(tenantID) == "" || h == nil || h.Store == nil || len(targets) == 0 {
		return nil
	}
	var rows []sqlcheck.StatementRow
	for _, target := range targets {
		if strings.TrimSpace(target.InstanceID) == "" || strings.TrimSpace(target.DBName) == "" {
			continue
		}
		ok, _, msg, err := h.canActOnTarget(tenantID, target.InstanceID, target.DBName, userID)
		if err != nil {
			rows = append(rows, sqlcheck.StatementRow{Stage: "database", ErrorLevel: "ERROR", Message: err.Error(), SQL: sqlText})
			continue
		}
		if ok {
			continue
		}
		rows = append(rows, sqlcheck.StatementRow{
			Stage: "database", ErrorLevel: "ERROR", Message: h.decorateDMLTargetDeny(target, msg), SQL: sqlText,
		})
	}
	return rows
}

func dmlRowsResult(rows []sqlcheck.StatementRow) sqlcheck.Result {
	res := sqlcheck.Result{OK: false, Statements: rows}
	for _, row := range rows {
		res.Errors = append(res.Errors, map[string]any{"message": row.Message, "sql": row.SQL})
	}
	return res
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
