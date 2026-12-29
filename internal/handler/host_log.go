package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"auto-dba/internal/config"
	"auto-dba/internal/hostlog"
	"auto-dba/internal/store"
)

type logStore interface {
	AuthorizeLog(context.Context, string, string, string, string, bool) (store.LogActor, error)
	LogTarget(context.Context, store.LogActor, string, string) error
	LogAudit(context.Context, store.LogActor, string, string, string, int, string) error
}

type boundLogStore interface {
	AuthorizeBoundLog(context.Context, string, store.LogPeer, hostlog.Policy, hostlog.Query) (store.LogActor, hostlog.Binding, error)
}

type LogHandler struct {
	db     logStore
	policy func() (hostlog.Policy, error)
	fetch  func(context.Context, hostlog.Certificates, hostlog.Rule, hostlog.Job) (hostlog.Result, error)
	now    func() time.Time
}

func readLogPolicy() (hostlog.Policy, error) {
	var p hostlog.Policy
	if hostlog.LoadFile(config.Snapshot().HostLogs.PolicyFile, &p) != nil || !p.Ready() {
		return hostlog.Policy{}, hostlog.ErrPolicy
	}
	return p, nil
}

func NewLogHandler(db *store.DB) *LogHandler {
	return &LogHandler{db: db, policy: readLogPolicy, fetch: hostlog.Fetch, now: time.Now}
}

type logRequest struct {
	id, host, source string
	actor            store.LogActor
	policy           hostlog.Policy
}

func logStatus(err error) (int, string) {
	switch {
	case err == nil:
		return 200, "ok"
	case errors.Is(err, hostlog.ErrInvalid):
		return 400, "invalid_request"
	case errors.Is(err, hostlog.ErrLarge):
		return 413, "too_large"
	case errors.Is(err, store.ErrLogDenied):
		return 401, "unauthorized"
	case errors.Is(err, store.ErrLogForbidden):
		return 403, "forbidden"
	case errors.Is(err, hostlog.ErrTime):
		return 503, "time_boundary_unknown"
	case errors.Is(err, hostlog.ErrParse):
		return 503, "unsupported_format"
	case errors.Is(err, hostlog.ErrLoad):
		return 503, "host_busy"
	case errors.Is(err, hostlog.ErrScope):
		return 404, "not_available"
	case errors.Is(err, hostlog.ErrBudget):
		return 429, "rate_limit"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return 504, "timeout"
	default:
		return 503, "unavailable"
	}
}
func (h *LogHandler) execute(ctx context.Context, r *http.Request, s *logRequest, at time.Time) (body []byte, err error) {
	if r.URL.EscapedPath() != hostlog.Route || r.Method != "POST" || !hostlog.IsJSON(r) {
		return nil, hostlog.ErrInvalid
	}
	header := r.Header.Get("Authorization")
	raw, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 || len(raw) > 128 || !strings.HasPrefix(raw, store.PATPrefix) {
		return nil, store.ErrLogDenied
	}
	legacy := strings.HasPrefix(raw, store.HostLogPrefix)
	if !legacy && s.policy.Version != hostlog.BindingVersion {
		return nil, errLogScope
	}
	if len(r.Header.Values("X-Forwarded-For")) > 1 || len(r.Header.Values("X-Forwarded-Proto")) > 1 {
		return nil, store.ErrLogForbidden
	}
	peer := store.LogPeer{Remote: r.RemoteAddr, Forwarded: r.Header.Get("X-Forwarded-For"), Proto: r.Header.Get("X-Forwarded-Proto"), TLS: r.TLS != nil}
	var binding hostlog.Binding
	var q hostlog.Query
	var f hostlog.Filter
	if !legacy {
		q, f, err = hostlog.Parse(r.Body, at)
		if err != nil {
			return nil, err
		}
	}
	auth := func() (store.LogActor, error) {
		if legacy {
			return h.db.AuthorizeLog(ctx, raw, peer.Remote, peer.Forwarded, peer.Proto, peer.TLS)
		}
		db, ok := h.db.(boundLogStore)
		if !ok {
			return store.LogActor{}, store.ErrLogForbidden
		}
		a, b, e := db.AuthorizeBoundLog(ctx, raw, peer, s.policy, q)
		if e != nil {
			return store.LogActor{}, e
		}
		if b.Identity != actorIdentity(a) || a.LogGrant != b.LogGrant || !b.Active() {
			return store.LogActor{}, store.ErrLogForbidden
		}
		binding = b
		return a, nil
	}
	a, err := auth()
	if err != nil {
		return nil, err
	}
	s.actor = a
	var job hostlog.Job
	var rule hostlog.Rule
	if legacy {
		q, f, err = hostlog.Parse(r.Body, at)
		if err != nil {
			return nil, err
		}
		job, rule, err = s.policy.Resolve(actorIdentity(a), q, f, s.id, at)
	} else {
		rule = binding.Rule
		job, err = binding.Job(q, f, s.id, at, a.Until)
	}
	if err != nil {
		return nil, err
	}
	check := func() error {
		if e := h.db.LogTarget(ctx, a, job.Host, job.Agent); e != nil {
			if errors.Is(e, store.ErrLogDenied) {
				return hostlog.ErrScope
			}
			return e
		}
		return ctx.Err()
	}
	if err = check(); err != nil {
		return nil, err
	}
	s.host, s.source = job.Host, job.Source
	result, err := h.fetch(ctx, s.policy.Transport, rule, job)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	body, err = hostlog.BuildReport(job, result)
	if err != nil {
		return nil, err
	}
	// A response is released only if the same grant, membership, source IP,
	// policy generation, host binding and file selection are still authorized.
	next, e := h.policy()
	if e != nil || !reflect.DeepEqual(next, s.policy) || !job.Expires.After(h.now()) {
		clear(body)
		return nil, hostlog.ErrPolicy
	}
	fresh, e := auth()
	if e != nil || fresh != a {
		clear(body)
		return nil, store.ErrLogDenied
	}
	if e := check(); e != nil {
		clear(body)
		return nil, e
	}
	return body, nil
}

func actorIdentity(a store.LogActor) hostlog.Identity {
	return hostlog.Identity{User: a.User, Tenant: a.Tenant, Grant: a.Grant, Token: a.Token}
}

var errLogScope = errors.New("log scope required")

// Query has its own PAT-only gate. The general gate captures response bodies,
// so it must never run before or after this route.
func (h *LogHandler) Query(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Abort()
	at := h.now().UTC()
	ctx, cancel := context.WithTimeout(c.Request.Context(), hostlog.Deadline)
	defer cancel()
	s := logRequest{id: uuid.NewString()}
	var body []byte
	var err error
	func() {
		defer func() {
			if recover() != nil {
				err = hostlog.ErrUnavailable
			}
		}()
		s.policy, err = h.policy()
		if err != nil || !s.policy.Ready() {
			s.policy = hostlog.Policy{}
			err = hostlog.ErrPolicy
			return
		}
		body, err = h.execute(ctx, c.Request, &s, at)
	}()
	defer clear(body)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	status, code := logStatus(err)
	if err == errLogScope {
		status, code = 403, "scope_required"
	}
	if s.policy.Ready() {
		auditCtx := ctx
		if ctx.Err() != nil {
			var stop context.CancelFunc
			auditCtx, stop = context.WithTimeout(context.WithoutCancel(ctx), 250*time.Millisecond)
			defer stop()
		}
		if e := h.db.LogAudit(auditCtx, s.actor, s.id, s.host, s.source, status, code); e != nil {
			log.Print("host_log.audit_unavailable")
			status, code = 503, "unavailable"
		}
	}
	if ctx.Err() != nil {
		status, code = 504, "timeout"
	}
	if status != 200 {
		body, _ = json.Marshal(map[string]string{"code": code, "message": "日志查询未完成", "request_id": s.id})
	}
	c.Data(status, "application/json", body)
}
