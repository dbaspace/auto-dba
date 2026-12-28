package handler

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"auto-dba/internal/config"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
	"auto-dba/internal/ticketver"
	"github.com/gin-gonic/gin"
)

type historyAuthority interface {
	TicketReviewRole(context.Context, store.TicketReviewActor) store.TicketReviewRole
	UserIsPlatformAdmin(string) (bool, error)
}

func historyAdmin(c *gin.Context, db historyAuthority) bool {
	if !store.IsBuiltinAdminUser(&store.User{Username: middleware.Username(c)}) || middleware.TicketReviewRole(c, db) != store.ReviewBuiltinAdmin {
		return false
	}
	ok, err := db.UserIsPlatformAdmin(middleware.UserID(c))
	return err == nil && ok
}

func activeHistoryPairs(events []store.DDLEvent) map[[2]string]bool {
	pairs := map[[2]string]bool{}
	for _, e := range events {
		switch e.Kind {
		case "link", "unlink", "create":
			key := [2]string{e.TestID, e.ProdID}
			if e.Kind == "link" && e.HistoryActorID != "" {
				pairs[key] = true
			} else {
				delete(pairs, key)
			}
		}
	}
	return pairs
}

func historyBlocks(events []store.DDLEvent, changes []store.DDLChange) map[string]bool {
	blocked := map[string]bool{}
	links := map[[2]string]bool{}
	for _, g := range changes {
		for _, ids := range [][]string{g.Tests, g.Prods} {
			for _, id := range ids {
				blocked[id] = true
			}
		}
	}
	for _, e := range events {
		switch e.Kind {
		case store.PublicationKind:
			blocked[e.ProdID] = true
			if e.Publication == nil || e.Publication.SourceTenantID == "" {
				blocked[e.TestID] = true
			}
		case "link", "unlink", "create":
			links[[2]string{e.TestID, e.ProdID}] = e.Kind != "unlink"
		}
	}
	for pair, on := range links {
		if on {
			blocked[pair[1]] = true
		}
	}
	return blocked
}

func (r releaseRow) historyEligible() bool {
	return !r.Removed && !r.Closed && r.Kind == "test" && !r.Restricted && r.TenantID != "" && len(r.TestTickets) == 1 && r.TestTickets[0].Status == store.StatusExecuted &&
		len(r.ProdTickets) == 0 && r.ProdScope > 0 && r.Auto == awaitingProdTicket && r.Completeness == "不完整" &&
		r.Change == nil && r.StatementTotal == 0 && r.Intent == "" && r.Override == "" && !r.Review
}
func (r *releaseRow) setHistoryActions(tid, uid string) {
	if r.Restricted || r.Kind != "test" || r.Change != nil || r.StatementTotal > 0 || uid == "" {
		return
	}
	for _, t := range r.ProdTickets {
		if r.historyOwners[t.TicketID] == uid {
			r.HistoryUndo = append(r.HistoryUndo, t.TicketID)
		}
	}
	r.HistoryLink = r.historyEligible()
	if r.TenantID != tid {
		r.HistorySwitch = r.HistoryLink || len(r.HistoryUndo) > 0
		r.HistoryLink = false
		r.HistoryUndo = nil
	}
}

type historyQuery struct {
	No, DB, User string
	Start, End   time.Time
	Page         int
}

const historyPageSize = 10

var historyZone = time.FixedZone("UTC+8", 8*3600)

func historyDate(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.ParseInLocation(time.DateOnly, s, historyZone)
}
func readHistoryQuery(c *gin.Context) (historyQuery, error) {
	q := historyQuery{No: strings.TrimSpace(c.Query("no")), User: strings.TrimSpace(c.Query("user")), DB: strings.TrimSpace(c.Query("db")), Page: 1}
	if q.No != "" {
		return q, nil
	}
	var err error
	q.Page, err = strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || q.Page < 1 || q.Page > 10000000 {
		return q, errors.New("分页参数无效")
	}
	q.Start, err = historyDate(c.Query("start"))
	if err != nil {
		return q, err
	}
	q.End, err = historyDate(c.Query("end"))
	if !q.End.IsZero() {
		q.End = q.End.AddDate(0, 0, 1)
	}
	if !q.End.IsZero() && !q.Start.Before(q.End) {
		return q, errors.New("日期范围无效")
	}
	return q, err
}
func (q historyQuery) matches(t store.ReleaseDDL) bool {
	if q.No != "" {
		return strings.EqualFold(q.No, t.TicketNo)
	}
	at, _ := time.Parse(time.RFC3339, t.CreatedAt)
	return (q.User == "" || strings.EqualFold(q.User, t.Submitter)) && strings.Contains(strings.ToLower(t.DBName), strings.ToLower(q.DB)) &&
		(q.Start.IsZero() || !at.Before(q.Start)) && (q.End.IsZero() || !at.IsZero() && at.Before(q.End))
}

type historyItem struct {
	rules                string
	Current              string   `json:"current_service"`
	Notes                []string `json:"notes,omitempty"`
	Comparison           string   `json:"comparison,omitempty"`
	TextSame             bool     `json:"text_same"`
	verified, equivalent bool
	sha                  string
	ID                   string   `json:"id"`
	No                   string   `json:"no"`
	Created              string   `json:"created"`
	Executed             string   `json:"executed,omitempty"`
	Submitter            string   `json:"submitter"`
	Service              string   `json:"service"`
	Status               string   `json:"status"`
	Version              int      `json:"version"`
	Targets              []string `json:"targets"`
	Landed               []string `json:"landed,omitempty"`
	Same                 bool     `json:"same"`
	SQL                  string   `json:"sql,omitempty"`
	delta                time.Duration
}

func (b *releaseBoard) historyOwned(t store.ReleaseDDL, tid string) bool {
	key := t.InstanceID + "\x00" + t.DBName
	return tid != "" && t.TenantID == tid && b.instanceOwners[t.InstanceID] == tid && b.owners[key] == tid && b.registered[key] != "" && (t.DatabaseID == "" || t.DatabaseID == b.registered[key])
}
func historyTicket(t store.ReleaseDDL) historyItem {
	return historyItem{rules: t.NeedRollback, Current: t.EffectiveServices(), ID: t.ID, No: t.TicketNo, Created: t.CreatedAt, Status: boardTicketStatus(t.Status), Submitter: t.Submitter, Service: t.BizServiceID, Version: t.CurrentVersionNo}
}

func (b *releaseBoard) historyCandidate(test releaseRow, p store.ReleaseDDL) (historyItem, bool) {
	item := historyTicket(p)
	if !b.historyOwned(p, test.TenantID) || test.Engine == "" {
		return item, false
	}
	side := releaseSide{issue: p, engine: test.Engine}
	ids := ddlDataSourceIDs(p.NeedRollback, p.InstanceID)
	if !slices.Contains(ids, p.InstanceID) {
		return item, false
	}
	seen := map[string]bool{}
	for _, d := range b.Targets {
		if !slices.Contains(ids, d.Instance) || !targetMatches(d, side) {
			continue
		}
		if b.instanceOwners[d.Instance] != test.TenantID || !slices.ContainsFunc(test.Databases, func(db releaseDB) bool {
			return db.RegisteredID == d.ID && db.InstanceID == d.Instance && db.DBName == d.DB
		}) {
			return item, false
		}
		seen[d.Instance] = true
		item.Targets = append(item.Targets, strings.Join([]string{d.Env, d.Name, d.DB}, " / "))
	}
	if len(seen) != len(ids) || len(seen) == 0 {
		return item, false
	}
	a, _ := time.Parse(time.RFC3339, test.TestCreatedAt)
	z, _ := time.Parse(time.RFC3339, p.CreatedAt)
	item.delta = a.Sub(z).Abs()
	return item, true
}

func (b *releaseBoard) historyCandidates(test releaseRow, q historyQuery, selected []string) ([]historyItem, int, string) {
	var items []historyItem
	msg := "未找到可用的生产工单"
	for _, r := range b.Data {
		if r.TenantID != test.TenantID || r.Restricted || r.Removed {
			continue
		}
		if q.No != "" && (slices.ContainsFunc(r.ProdTickets, func(p prodTicket) bool { return !p.Restricted && strings.EqualFold(q.No, p.TicketNo) }) || r.Kind == "prod" && len(r.members) == 1 && strings.EqualFold(q.No, r.members[0].TicketNo)) {
			msg = b.productionProblem(test, r)
		}
		if r.Kind != "prod" || r.Referenced || r.Change != nil || r.StatementTotal > 0 || len(r.members) != 1 || b.blockedHistory[r.TestTicketID] || r.Engine != test.Engine {
			continue
		}
		p := r.members[0]
		if len(selected) > 0 && !slices.Contains(selected, p.ID) || !q.matches(p) {
			continue
		}
		item, ok := b.historyCandidate(test, p)
		if !ok {
			continue
		}
		item.Same = test.sqlKey != "" && test.sqlKey == r.sqlKey && test.LogicalSHA == r.LogicalSHA
		item.describe(test, r, p)
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b historyItem) int {
		if a.Same != b.Same {
			if a.Same {
				return -1
			}
			return 1
		}
		if a.equivalent != b.equivalent {
			if a.equivalent {
				return -1
			}
			return 1
		}
		if a.verified != b.verified {
			if a.verified {
				return -1
			}
			return 1
		}
		if a.delta < b.delta {
			return -1
		}
		if a.delta > b.delta {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	total := len(items)
	if len(selected) == 0 {
		start := min(total, (max(q.Page, 1)-1)*historyPageSize)
		items = items[start:min(total, start+historyPageSize)]
	}
	if total != 0 {
		msg = ""
	}
	return items, total, msg
}

type historyRequest struct {
	Kind   string   `json:"kind"`
	IDs    []string `json:"ids"`
	Reason string   `json:"reason"`
	Basis  string   `json:"basis"`
}

func (r *historyRequest) valid(write bool) bool {
	if r.Kind != "link" && r.Kind != "unlink" || len(r.IDs) > 100 || len(uniqueTrimmedIDs(r.IDs)) != len(r.IDs) || r.Kind == "unlink" && len(r.IDs) != 1 {
		return false
	}
	r.Reason = strings.TrimSpace(r.Reason)
	slices.Sort(r.IDs)
	return !write || len(r.IDs) > 0 && len(r.Basis) == 64 && r.Reason != "" && len(r.Reason) <= 1000
}

func historySource(b *releaseBoard, id, tid, uid string, req historyRequest) (releaseRow, store.ReleaseDDL, bool) {
	for _, r := range b.Data {
		if r.Removed || r.TestTicketID != id || r.TenantID != tid || r.Restricted || r.Kind != "test" || r.Change != nil || r.StatementTotal != 0 || b.blockedHistory[id] || len(r.TestTickets) != 1 {
			continue
		}
		if req.Kind == "link" && !r.historyEligible() || req.Kind == "unlink" && r.historyOwners[req.IDs[0]] != uid {
			continue
		}
		for _, t := range r.members {
			if t.ID == id && b.historyOwned(t, tid) && t.Status == store.StatusExecuted {
				return r, t, true
			}
		}
	}
	return releaseRow{}, store.ReleaseDDL{}, false
}

func (h *TicketHandler) hydrateHistory(ctx context.Context, tid string, items []historyItem) error {
	ids := make([]string, len(items))
	index := map[string]int{}
	var services []string
	for i, t := range items {
		ids[i] = t.ID
		index[t.ID] = i
		services = append(services, strings.Split(t.Service+","+t.Current, ",")...)
	}
	names, err := h.Store.BizServiceNames(uniqueTrimmedIDs(services))
	if err != nil {
		return err
	}
	label := func(ids string) string {
		labels := []string{}
		for _, id := range uniqueTrimmedIDs(strings.Split(ids, ",")) {
			if names[id] != "" {
				labels = append(labels, names[id])
			} else {
				labels = append(labels, id)
			}
		}
		return strings.Join(labels, "、")
	}
	for i, t := range items {
		items[i].Service = label(t.Service)
		items[i].Current = label(t.Current)
	}
	if err := h.Store.BoardSQL(ctx, ids, func(tenant, id, raw string) {
		if i, ok := index[id]; ok && tenant == tid {
			items[i].sha = ticketver.LogicalSHA(store.IssueTypeDDL, raw, items[i].rules)
			items[i].SQL = raw
		}
	}); err != nil {
		return err
	}
	if err := h.Store.BoardExecution(ctx, ids, func(tenant, id, raw string) {
		if i, ok := index[id]; ok && tenant == tid {
			if result := ticketexec.Parse(raw); result != nil {
				items[i].Executed = result.EndedAt
			}
			for k := range execSuccessKeys(raw) {
				items[i].Landed = append(items[i].Landed, strings.ReplaceAll(k, "\x00", " / "))
			}
		}
	}); err != nil {
		return err
	}
	return h.Store.PublicationRevisions(ctx, ids, func(tenant, id, instance, db, sha string) {
		if i, ok := index[id]; ok && tenant == tid && items[i].sha != "" && sha == items[i].sha {
			items[i].Landed = append(items[i].Landed, "版本记录 "+instance+" / "+db)
		}
	})
}

func historyReplay(events []store.DDLEvent, a store.TicketReviewActor, id string, r historyRequest) bool {
	seen := map[string]bool{}
	for _, e := range events {
		if e.TenantID == a.TenantID && e.TestID == id && e.Kind == r.Kind && e.HistoryActorID == a.UserID && e.Basis == r.Basis && e.Reason == r.Reason {
			seen[e.ProdID] = true
		}
	}
	return len(seen) == len(r.IDs) && len(seen) > 0 && !slices.ContainsFunc(r.IDs, func(id string) bool { return !seen[id] })
}

func (h *TicketHandler) DDLHistoryLink(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if c.Request.Method == http.MethodGet && c.Query("kind") == "intent" {
		h.previewDDLIntent(c)
		return
	}
	if !historyAdmin(c, h.Store) {
		c.JSON(403, gin.H{"message": "无历史工单修复权限"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	a := middleware.ReviewActor(c)
	if c.Query("kind") == "handling" {
		h.handleDDLCase(ctx, c, a, nil)
		return
	}
	tid, id := a.TenantID, c.Param("id")
	write := c.Request.Method == http.MethodPost
	req := historyRequest{Kind: c.DefaultQuery("kind", "link"), IDs: c.QueryArray("id")}
	if write && c.ShouldBindJSON(&req) != nil || !req.valid(write) {
		c.JSON(400, gin.H{"message": "请核对选择、预览依据和操作原因"})
		return
	}
	fail := func() {
		c.JSON(409, gin.H{"message": "工单、权限或关联依据已变化，请刷新后重新核对"})
	}
	if write {
		events, err := h.Store.DDLEvents(tid)
		if err != nil {
			fail()
			return
		}
		if historyReplay(events, a, id, req) {
			c.JSON(200, gin.H{"saved": true, "replayed": true})
			return
		}
	}
	revision, err := h.Store.BoardRevision(ctx, tid)
	if err != nil {
		fail()
		return
	}
	b, err := h.listReleaseGroups(ctx, boardAudience{Tenant: tid, Scope: tid, UserID: a.UserID, View: "history-repair"}, write, nil)
	if err != nil {
		fail()
		return
	}
	test, original, ok := historySource(b, id, tid, a.UserID, req)
	if !ok {
		fail()
		return
	}
	if req.Kind == "link" {
		used, err := h.Store.PublishedDDLTests(ctx, []string{id})
		if err != nil || used[id] {
			fail()
			return
		}
	}
	source := historyTicket(original)
	source.Targets = []string{test.TestTickets[0].Env + " / " + original.InstanceID + " / " + original.DBName}
	if len(req.IDs) == 0 {
		q, err := readHistoryQuery(c)
		if err != nil {
			c.JSON(400, gin.H{"message": "请检查日期或页码"})
			return
		}
		items, total, msg := b.historyCandidates(test, q, nil)
		if len(items) > 0 {
			page := append([]historyItem{source}, items...)
			if h.hydrateHistory(ctx, tid, page) != nil {
				fail()
				return
			}
			source, items = page[0], page[1:]
			for i, p := range items {
				items[i].Comparison = compareHistorySQL(source.SQL, p.SQL)
				items[i].TextSame = sameDDLText(source.SQL, p.SQL)
				items[i].SQL = ""
			}
			source.SQL = ""
			current, err := h.Store.BoardRevision(ctx, tid)
			if err != nil || current != revision {
				fail()
				return
			}
		} else {
			source = historyItem{}
		}
		c.JSON(200, gin.H{"items": items, "total": total, "message": msg, "tenant": test.Tenant, "test": source})
		return
	}
	var items []historyItem
	if req.Kind == "link" {
		items, _, _ = b.historyCandidates(test, historyQuery{}, req.IDs)
	} else {
		for _, p := range test.members {
			if p.ID != req.IDs[0] {
				continue
			}
			if item, ok := b.historyCandidate(test, p); ok {
				items = append(items, item)
			}
		}
	}
	if len(items) != len(req.IDs) {
		fail()
		return
	}
	all := append([]historyItem{source}, items...)
	if h.hydrateHistory(ctx, tid, all) != nil {
		fail()
		return
	}
	source, items = all[0], all[1:]
	var changes []store.DDLEvent
	for i, p := range items {
		if p.SQL == "" || source.SQL == "" {
			fail()
			return
		}
		if req.Kind == "unlink" {
			items[i].Same = source.sha == p.sha && sameDDLText(source.SQL, p.SQL)
		}
		items[i].Comparison = compareHistorySQL(source.SQL, p.SQL)
		items[i].TextSame = sameDDLText(source.SQL, p.SQL)
		changes = append(changes, store.DDLEvent{
			TenantID: tid, TestID: id, ProdID: p.ID, Kind: req.Kind, Value: p.No,
			Actor: a.Username, HistoryActorID: a.UserID, Reason: req.Reason,
			Tickets: []string{source.No, p.No}, Previous: test.status(), Scope: p.Targets,
			HistoryVersions: []int{source.Version, p.Version},
		})
	}
	after, err := h.queryReleaseBoard(ctx, tid, "", id, "", nil, changes...)
	if err != nil || len(after.Data) != 1 {
		fail()
		return
	}
	row := after.Data[0]
	for _, p := range items {
		linked := slices.ContainsFunc(row.ProdTickets, func(ref prodTicket) bool { return ref.TicketID == p.ID })
		if linked != (req.Kind == "link") {
			fail()
			return
		}
	}
	current, err := h.Store.BoardRevision(ctx, tid)
	if err != nil || current != revision {
		fail()
		return
	}
	basis := releaseHash([]any{tid, a.UserID, id, req.Kind, req.IDs, revision, config.Snapshot().Ticket.EnvGroups, test.Basis, row.Basis, source.Version, test.serviceIDs, row.serviceIDs})
	if write {
		if req.Basis != basis {
			fail()
			return
		}
		for i := range changes {
			changes[i].Basis = basis
		}
		if err := h.Store.SaveHistoryLinks(ctx, a, revision, changes); err != nil {
			fail()
			return
		}
	}
	c.JSON(200, gin.H{"saved": write, "basis": basis, "test": source, "items": items, "tenant": test.Tenant, "state": row.status(), "completeness": row.Completeness, "done": row.ProdDone, "total": row.ProdScope, "reasons": row.Reasons})
}
