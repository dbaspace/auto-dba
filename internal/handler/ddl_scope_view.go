package handler

import (
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
	"strings"
)

// Only this projection leaves the server. Never expose persisted registration
// IDs, the confirmation basis or addresses belonging to another viewer.
type scopeLabel struct {
	Env      string `json:"env"`
	Instance string `json:"instance"`
	Name     string `json:"name"`
	DB       string `json:"db"`
}

type scopeBucket struct {
	Count int          `json:"count"`
	Envs  int          `json:"envs"`
	Items []scopeLabel `json:"items,omitempty"`
}

type scopeSummary struct {
	TestNo   string      `json:"test_no"`
	ProdID   string      `json:"prod_id,omitempty"`
	Actor    string      `json:"actor,omitempty"`
	At       string      `json:"at,omitempty"`
	Decision string      `json:"decision"`
	Matched  int         `json:"matched"`
	Envs     int         `json:"envs"`
	Previous scopeBucket `json:"previous"`
	Selected scopeBucket `json:"selected"`
	Excluded scopeBucket `json:"excluded"`
}

type scopeAccess map[string]*store.Database

func (h *TicketHandler) scopeVisibility(c *gin.Context, scopes []*store.PublicationScope, grants map[string]bool) (scopeAccess, error) {
	tid := middleware.TenantID(c)
	var ids []string
	for _, s := range scopes {
		for _, d := range s.Matched {
			ids = append(ids, d.ID)
		}
	}
	if len(ids) == 0 || tid == "" {
		return nil, nil
	}
	dbs, err := h.Store.GetDatabasesByIDsContext(c.Request.Context(), ids)
	if err != nil {
		return nil, err
	}
	viewer := viewerForRequest(h.Store, c)(tid)
	for id, d := range dbs {
		if d.TenantID != tid || !(d.VisibleTo(viewer) || grants[id]) {
			delete(dbs, id)
		}
	}
	return dbs, nil
}

func summarizeScope(s *store.PublicationScope, e store.DDLEvent, access scopeAccess) scopeSummary {
	out := scopeSummary{TestNo: s.TestNo, ProdID: e.ProdID, Decision: s.Decision, Matched: len(s.Matched)}
	if e.ProdID != "" {
		out.Actor = e.Actor
		out.At = e.At
	}
	if e.Publication != nil && e.Publication.SourceTenantID != "" {
		out.TestNo = "跨租户测试单"
	}
	buckets := map[string]*scopeBucket{}
	for _, id := range s.Planned {
		buckets[id] = &out.Previous
	}
	for _, id := range e.Targets {
		buckets[id] = &out.Selected
	}
	for _, id := range s.Excluded {
		buckets[id] = &out.Excluded
	}
	envs := map[string]bool{}
	seen := map[*scopeBucket]map[string]bool{}
	for _, target := range s.Matched {
		bucket := buckets[target.ID]
		if bucket == nil {
			continue
		}
		if seen[bucket] == nil {
			seen[bucket] = map[string]bool{}
		}
		seen[bucket][target.Env] = true
		envs[target.Env] = true
		bucket.Count++
		bucket.Envs = len(seen[bucket])
		db := access[target.ID]
		if e.TenantID == "" || db == nil || db.TenantID != e.TenantID || db.InstanceID != target.Instance || db.DBName != target.DB {
			continue
		}
		bucket.Items = append(bucket.Items, scopeLabel{Env: target.Env, Instance: target.Instance, Name: target.Name, DB: target.DB})
	}
	out.Envs = len(envs)
	return out
}

func (r *releaseRow) addBoardEvent(e store.DDLEvent) {
	if e.Handling != nil {
		switch e.Handling.Action {
		case store.HistoricalIntent:
			if e.Previous == "" {
				e.Previous = "正常"
			}
			if e.Value == "" {
				e.Value = "恢复正常"
			}
		case "remove":
			e.Kind = "wrong_database"
			e.Value = "已移出版本管理"
		case "restore":
			e.Kind = "wrong_database"
			e.Value = "已恢复到版本管理"
		}
		e.Handling = nil
		e.Basis = ""
	}
	if e.ForceStatus != nil {
		audit := *e.ForceStatus
		audit.ActorID, audit.RequestID, audit.Digest = "", "", ""
		e.ForceStatus = &audit
	}
	if e.Publication != nil && (e.Publication.ReleaseScope != nil || e.Publication.ServiceBasis != nil || e.Publication.MixedBasis != "") {
		if e.Publication.ReleaseScope != nil {
			r.scopeEvents = append(r.scopeEvents, e)
		}
		pub := *e.Publication
		pub.ReleaseScope = nil
		pub.ServiceBasis = nil
		pub.MixedBasis = ""
		e.Publication = &pub
	}
	if e.Publication != nil && e.Publication.SourceTenantID != "" {
		e.TestID = ""
		e.Publication = nil
	}
	if e.Kind == "link" || e.Kind == "unlink" || e.Kind == "create" {
		if r.historyOwners == nil {
			r.historyOwners = map[string]string{}
		}
		delete(r.historyOwners, e.ProdID)
		if e.Kind == "link" && e.HistoryActorID != "" {
			r.historyOwners[e.ProdID] = e.HistoryActorID
		}
		e.HistoryActorID = ""
	}
	if e.Kind == store.ServiceEditKind && e.Edit != nil {
		var before, after []string
		for _, id := range strings.Split(e.Previous, ",") {
			if name := e.Edit.Before[id]; name != "" {
				before = append(before, name)
			}
		}
		for _, id := range strings.Split(e.Value, ",") {
			if name := e.Services[id]; name != "" {
				after = append(after, name)
			}
		}
		e.Previous = strings.Join(before, "、")
		if e.Previous == "" {
			e.Previous = "未绑定"
		}
		e.Value = strings.Join(after, "、")
		for _, m := range r.members {
			if m.ID == e.TestID {
				e.Value += " · " + m.TicketNo
			}
		}
		e.Edit = nil
		e.Basis = ""
		e.Services = nil
	}
	e.Source = ""
	r.Events = append(r.Events, e)
}

// Called after pagination, on per-viewer copies of the cached rows.
func (h *TicketHandler) showBoardScopes(c *gin.Context, rows []releaseRow, granted map[string]string) error {
	var scopes []*store.PublicationScope
	for _, r := range rows {
		if !r.Restricted && r.TenantID == middleware.TenantID(c) {
			for _, e := range r.scopeEvents {
				scopes = append(scopes, e.Publication.ReleaseScope)
			}
		}
	}
	grants := map[string]bool{}
	for id := range granted {
		grants[id] = true
	}
	visible, err := h.scopeVisibility(c, scopes, grants)
	if err != nil {
		return err
	}
	for i := range rows {
		r := &rows[i]
		if r.Restricted {
			continue
		}
		for _, e := range r.scopeEvents {
			r.ScopeHistory = append(r.ScopeHistory, summarizeScope(e.Publication.ReleaseScope, e, visible))
		}
	}
	return nil
}
