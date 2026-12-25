package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"auto-dba/internal/config"
	"auto-dba/internal/sessionstore"
	"auto-dba/internal/store"
)

const (
	CtxUserID        = "user_id"
	CtxUsername      = "username"
	CtxRole          = "role"
	CtxTenantID      = "tenant_id"
	CtxTenantCode    = "tenant_code"
	CtxImpersonate   = "tenant_impersonate"
	CtxJTI           = "jti"
	CtxAuthKind      = "auth_kind"   // jwt | pat
	CtxTokenID       = "token_id"    // PAT id
	CtxClientType    = "client_type" // mcp | cli | local_ai | browser | machine
	CtxGrantID       = "grant_id"
	CtxPATScopes     = "pat_scopes"
	CtxPATDataTenant = "pat_data_tenant" // PAT 放行该库的成员租户，查询审计用它而不是授权租户
	HeaderTenantID   = "X-Tenant-Id"
	HeaderClientType = "X-Client-Type"
)

// SessionGate 可选 Redis 会话校验；nil 或不启用时鉴权与改造前一致。
// Valid 的 renewed 非零表示本次把过期时间延长到该时刻。
type SessionGate interface {
	Enabled() bool
	FailOpen() bool
	Valid(ctx context.Context, userID, jti string) (ok bool, renewed time.Time, err error)
}

type Claims struct {
	UserID      string `json:"uid"`
	Username    string `json:"sub_name"`
	Role        string `json:"role"`
	TenantID    string `json:"tid,omitempty"`
	TenantCode  string `json:"tcode,omitempty"`
	Impersonate bool   `json:"imp,omitempty"`
	ExtendDate  string `json:"edd,omitempty"` // 东八区日期，当天已按自然日延长过
	jwt.RegisteredClaims
}

func SignToken(secret, userID, username, role, tenantID, tenantCode string, ttl time.Duration) (string, error) {
	tok, _, err := SignSessionToken(secret, userID, username, role, tenantID, tenantCode, false, ttl)
	return tok, err
}

func SignTokenFull(secret, userID, username, role, tenantID, tenantCode string, impersonate bool, ttl time.Duration) (string, error) {
	tok, _, err := SignSessionToken(secret, userID, username, role, tenantID, tenantCode, impersonate, ttl)
	return tok, err
}

// SignSessionToken 签发带 jti 的 JWT，返回 token 与 jti。
func SignSessionToken(secret, userID, username, role, tenantID, tenantCode string, impersonate bool, ttl time.Duration) (token, jti string, err error) {
	now := time.Now()
	jti = uuid.NewString()
	c := Claims{
		UserID:      userID,
		Username:    username,
		Role:        role,
		TenantID:    strings.TrimSpace(tenantID),
		TenantCode:  strings.TrimSpace(tenantCode),
		Impersonate: impersonate,
		ExtendDate:  sessionstore.ShanghaiDay(now),
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        jti,
			Subject:   username,
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString([]byte(secret))
	return token, jti, err
}

// ResignSessionToken 沿用原 jti 重签。exp 为现在 + ttl，延长日记今天。
func ResignSessionToken(secret string, src *Claims, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", errors.New("session claims required")
	}
	return ResignSessionTokenUntil(secret, src, time.Now().Add(ttl))
}

// ResignSessionTokenUntil 沿用原 jti，把 exp 设成绝对时间，延长日记今天。
func ResignSessionTokenUntil(secret string, src *Claims, exp time.Time) (string, error) {
	if strings.TrimSpace(secret) == "" || src == nil || strings.TrimSpace(src.ID) == "" || !exp.After(time.Now()) {
		return "", errors.New("session claims required")
	}
	now := time.Now()
	c := *src
	c.ExpiresAt = jwt.NewNumericDate(exp)
	c.IssuedAt = jwt.NewNumericDate(now)
	c.ExtendDate = sessionstore.ShanghaiDay(now)
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString([]byte(secret))
}

// stripBearer 去掉 Authorization 前缀。
func stripBearer(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(raw), "bearer ") {
		return strings.TrimSpace(raw[7:])
	}
	return raw
}

// looksLikeJWT 粗判 JWT 外形（payload 以 eyJ 开头）。注意：Nacos accessToken 也可能是 eyJ…，不能单靠外形区分平台会话。
func looksLikeJWT(raw string) bool {
	return strings.HasPrefix(stripBearer(raw), "eyJ")
}

// isEmbedProxyPath 同源嵌入控制台代理：Authorization 常为第三方 JWT/token，平台会话在 Cookie。
func isEmbedProxyPath(path string) bool {
	return strings.HasPrefix(path, "/api/v1/nacos-proxy/") ||
		strings.HasPrefix(path, "/api/v1/ds-proxy/") ||
		strings.HasPrefix(path, "/api/v1/nacos-console/") ||
		strings.HasPrefix(path, "/api/v1/ds-console/")
}

// pickAuthCredential 选取平台鉴权凭据。
// nacos-proxy / ds-proxy：优先 Cookie（平台 JWT），因 Authorization 常为 Nacos/海豚签发的 eyJ token。
// 普通 API：优先像 JWT 的 Authorization，再 Cookie / query。
func pickAuthCredential(path, authHeader, cookie, query string) string {
	h := stripBearer(authHeader)
	ck := strings.TrimSpace(cookie)
	q := strings.TrimSpace(query)
	if isEmbedProxyPath(path) {
		if ck != "" {
			return ck
		}
		if q != "" {
			return q
		}
		return h
	}
	if h != "" && looksLikeJWT(h) {
		return h
	}
	if ck != "" && looksLikeJWT(ck) {
		return ck
	}
	if q != "" && looksLikeJWT(q) {
		return q
	}
	if h != "" {
		return h
	}
	if ck != "" {
		return ck
	}
	// PAT 只接受 Authorization，不从 URL 读取，避免令牌进入访问日志。
	if strings.HasPrefix(q, store.PATPrefix) {
		return ""
	}
	return q
}

// Auth 使用 config.CurrentJWT()（atomic，热更安全）；secret 参数保留兼容，优先 CurrentJWT。
// sessions 可为 nil：不启用 Redis 会话校验（默认，不影响现网）。
func Auth(secret *string, db *store.DB, sessions SessionGate, skipPrefixes ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		for _, p := range skipPrefixes {
			if path == p || strings.HasPrefix(path, p) {
				c.Next()
				return
			}
		}
		cookie := ""
		if ck, err := c.Cookie("token"); err == nil {
			cookie = ck
		}
		raw := pickAuthCredential(path, c.GetHeader("Authorization"), cookie, c.Query("access_token"))
		if raw == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"message": "unauthorized", "diagnostic_message": "authorization key is empty"})
			c.Abort()
			return
		}
		// 个人访问令牌（MCP/CLI/本地 AI）
		if db != nil && strings.HasPrefix(raw, store.PATPrefix) {
			pat, grant, u, perr := db.LookupValidClientPAT(raw)
			if perr != nil || pat == nil || u == nil || grant == nil {
				msg := "invalid personal access token"
				if perr != nil {
					msg = perr.Error()
				}
				c.JSON(http.StatusUnauthorized, gin.H{"message": "unauthorized", "diagnostic_message": msg})
				c.Abort()
				return
			}
			tid := strings.TrimSpace(grant.TenantID)
			tcode := ""
			if tid == "" {
				if ts, _ := db.ListUserTenants(u.ID); len(ts) > 0 {
					tid = ts[0].ID
					tcode = ts[0].Code
				}
			} else if t, _ := db.GetTenant(tid); t != nil {
				tcode = t.Code
			}
			if tid == "" {
				c.JSON(http.StatusForbidden, gin.H{"message": "访问授权未绑定租户且用户无可用租户", "diagnostic_message": "pat tenant empty"})
				c.Abort()
				return
			}
			c.Set(CtxUserID, u.ID)
			c.Set(CtxUsername, u.Username)
			c.Set(CtxRole, u.Role)
			c.Set(CtxTenantID, tid)
			c.Set(CtxTenantCode, tcode)
			c.Set(CtxImpersonate, false)
			c.Set(CtxJTI, "")
			c.Set(CtxAuthKind, "pat")
			c.Set(CtxTokenID, pat.ID)
			c.Set(CtxGrantID, grant.ID)
			if grant.FromClientApplication() {
				c.Set("client_application_grant", grant)
				pat.Scopes = store.ClientScopeQuery
			}
			c.Set(CtxPATScopes, pat.Scopes)
			ct := strings.TrimSpace(pat.ClientType)
			if h := strings.TrimSpace(c.GetHeader(HeaderClientType)); h != "" {
				ct = h
			}
			if ct == "" {
				ct = "machine"
			}
			c.Set(CtxClientType, strings.ToLower(ct))
			c.Next()
			return
		}
		sec := config.CurrentJWT()
		if sec == "" && secret != nil {
			sec = *secret
		}
		claims := &Claims{}
		tok, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
			return []byte(sec), nil
		})
		if err != nil || !tok.Valid {
			if errors.Is(err, jwt.ErrTokenExpired) {
				c.JSON(http.StatusUnauthorized, gin.H{
					"message":            "登录已过期，请重新登录",
					"code":               "session_expired",
					"diagnostic_message": "token expired",
				})
				c.Abort()
				return
			}
			c.JSON(http.StatusUnauthorized, gin.H{"message": "unauthorized", "diagnostic_message": "invalid token"})
			c.Abort()
			return
		}
		var pwdChanged string
		if db != nil && strings.TrimSpace(claims.UserID) != "" {
			u, uerr := db.GetUserByID(claims.UserID)
			if uerr == nil && u != nil {
				if u.IsLoginBlocked() {
					c.JSON(http.StatusUnauthorized, gin.H{"message": u.LoginBlockedMessage()})
					c.Abort()
					return
				}
				pwdChanged = u.PasswordChangedAt
			}
		}
		if tokenIssuedBeforePasswordChange(claims.IssuedAt, pwdChanged) {
			c.JSON(http.StatusUnauthorized, gin.H{
				"message":            "会话已失效，请重新登录",
				"code":               "session_revoked",
				"diagnostic_message": "password changed",
			})
			c.Abort()
			return
		}
		jti := strings.TrimSpace(claims.ID)
		var renewed time.Time
		if sessions != nil && sessions.Enabled() && jti != "" && !sessions.FailOpen() {
			var ok bool
			var verr error
			ok, renewed, verr = sessions.Valid(c.Request.Context(), claims.UserID, jti)
			if errors.Is(verr, sessionstore.ErrSessionExpired) {
				c.JSON(http.StatusUnauthorized, gin.H{
					"message":            "登录已过期，请重新登录",
					"code":               "session_expired",
					"diagnostic_message": "redis session expired",
				})
				c.Abort()
				return
			}
			if verr != nil {
				c.JSON(http.StatusServiceUnavailable, gin.H{
					"message": "会话服务暂不可用，请稍后重试", "code": "session_unavailable",
					"diagnostic_message": verr.Error(),
				})
				c.Abort()
				return
			}
			if !ok {
				c.JSON(http.StatusUnauthorized, gin.H{
					"message": "会话已失效，请重新登录", "code": "session_revoked",
					"diagnostic_message": "redis session missing",
				})
				c.Abort()
				return
			}
			if !renewed.IsZero() && db != nil {
				_ = db.TouchUserSessionExpire(jti, renewed.UTC().Format(time.RFC3339))
			}
		}
		renewAccessToken(c, sec, claims, sessions, renewed)
		c.Set(CtxUserID, claims.UserID)
		c.Set(CtxUsername, claims.Username)
		c.Set(CtxRole, claims.Role)
		c.Set(CtxTenantID, strings.TrimSpace(claims.TenantID))
		c.Set(CtxTenantCode, strings.TrimSpace(claims.TenantCode))
		c.Set(CtxImpersonate, claims.Impersonate)
		c.Set(CtxJTI, jti)
		c.Set(CtxAuthKind, "jwt")
		ct := strings.ToLower(strings.TrimSpace(c.GetHeader(HeaderClientType)))
		if ct == "" {
			ct = "browser"
		}
		c.Set(CtxClientType, ct)
		c.Next()
	}
}

type sessionTTLSource interface {
	SessionTTL() time.Duration
}

func redisSessionAuthority(sessions SessionGate) bool {
	return sessions != nil && sessions.Enabled() && !sessions.FailOpen()
}

// renewAccessToken 只在跨自然日、会话仍有效时换发。jti 不变，响应头交给前端保存。
// Redis 开启时以 Valid 返回的新过期时间为准；未启用 Redis 时按 JWT 延长日判断。
func renewAccessToken(c *gin.Context, secret string, claims *Claims, sessions SessionGate, renewed time.Time) {
	if claims == nil || strings.TrimSpace(secret) == "" || strings.TrimSpace(claims.ID) == "" {
		return
	}
	var exp time.Time
	switch {
	case !renewed.IsZero():
		exp = renewed
	case redisSessionAuthority(sessions):
		return
	default:
		var anchor time.Time
		if claims.IssuedAt != nil {
			anchor = claims.IssuedAt.Time
		}
		var cur time.Time
		if claims.ExpiresAt != nil {
			cur = claims.ExpiresAt.Time
		}
		if !sessionstore.VisitExtend(time.Now(), cur, claims.ExtendDate, anchor) {
			return
		}
		ttl := 24 * time.Hour
		if src, ok := sessions.(sessionTTLSource); ok {
			if d := src.SessionTTL(); d > 0 {
				ttl = d
			}
		}
		exp = time.Now().Add(ttl)
	}
	tok, err := ResignSessionTokenUntil(secret, claims, exp)
	if err != nil || tok == "" {
		return
	}
	c.Header("X-Access-Token", tok)
}

// tokenIssuedBeforePasswordChange 改密时间晚于 token 签发时间时，旧登录应失效。
// changedAt 为空表示从未改密。
func tokenIssuedBeforePasswordChange(issued *jwt.NumericDate, changedAt string) bool {
	changedAt = strings.TrimSpace(changedAt)
	if changedAt == "" {
		return false
	}
	changed, err := time.Parse(time.RFC3339, changedAt)
	if err != nil {
		return false
	}
	if issued == nil {
		return true
	}
	return issued.Time.Before(changed)
}

func JTI(c *gin.Context) string {
	v, _ := c.Get(CtxJTI)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func AuthKind(c *gin.Context) string {
	v, _ := c.Get(CtxAuthKind)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func TokenID(c *gin.Context) string {
	v, _ := c.Get(CtxTokenID)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func ClientType(c *gin.Context) string {
	v, _ := c.Get(CtxClientType)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func IsPATAuth(c *gin.Context) bool {
	return AuthKind(c) == "pat"
}

func Username(c *gin.Context) string {
	v, _ := c.Get(CtxUsername)
	s, _ := v.(string)
	return s
}

func UserID(c *gin.Context) string {
	v, _ := c.Get(CtxUserID)
	s, _ := v.(string)
	return s
}

func Role(c *gin.Context) string {
	v, _ := c.Get(CtxRole)
	s, _ := v.(string)
	return s
}

func TenantID(c *gin.Context) string {
	v, _ := c.Get(CtxTenantID)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func TenantCode(c *gin.Context) string {
	v, _ := c.Get(CtxTenantCode)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func IsImpersonating(c *gin.Context) bool {
	v, _ := c.Get(CtxImpersonate)
	b, _ := v.(bool)
	return b
}

// IsPrivileged 仅表示平台/租户内运维能力标签，不再用于绕过租户隔离。
func IsPrivileged(role string) bool {
	switch strings.ToLower(role) {
	case "admin", "platform_admin", "super_admin", "operator", "dba", "运维", "平台管理员":
		return true
	default:
		return false
	}
}

func IsAdminRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "admin", "platform_admin", "super_admin", "平台管理员":
		return true
	default:
		return false
	}
}

// TenantGuard 对业务 API 强制租户上下文；skipPrefixes 下的路径放行（登录选租户、平台租户治理等）。
func TenantGuard(db *store.DB, skipPrefixes ...string) gin.HandlerFunc {
	if db == nil {
		return tenantGuard(nil, skipPrefixes...)
	}
	return tenantGuard(db, skipPrefixes...)
}

func tenantGuard(db scopeStore, skipPrefixes ...string) gin.HandlerFunc {
	inner := tenantRequired(db)
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		for _, p := range skipPrefixes {
			if path == p || strings.HasPrefix(path, p) {
				c.Next()
				return
			}
		}
		inner(c)
	}
}

// tenantMemberDenied 说明成员校验失败。浏览器仍返回原来的句子。
// PAT 写明校验的是访问授权绑定的租户，CLI 不必传 X-Tenant-Id。
func tenantMemberDenied(c *gin.Context) (string, string) {
	const code = "tenant_member_required"
	if c == nil || !IsPATAuth(c) {
		return "无权访问该租户", code
	}
	label := TenantCode(c)
	if label == "" {
		label = TenantID(c)
	}
	if label == "" {
		label = "未知"
	}
	return "无权访问授权绑定的租户 " + label + "。CLI 不需要传 X-Tenant-Id", code
}

// TenantRequired 要求 JWT 含 tid，且用户为该租户有效成员（或平台 impersonate）。
// X-Tenant-Id 仅校验一致性，不能覆盖 JWT.tid。
func TenantRequired(db *store.DB) gin.HandlerFunc {
	if db == nil {
		return tenantRequired(nil)
	}
	return tenantRequired(db)
}

func tenantRequired(db scopeStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		tid := TenantID(c)
		if tid == "" {
			c.JSON(http.StatusBadRequest, gin.H{
				"message":            "请先选择租户",
				"need_tenant_select": true,
				"diagnostic_message": "jwt tid is empty",
			})
			c.Abort()
			return
		}
		if hdr := strings.TrimSpace(c.GetHeader(HeaderTenantID)); hdr != "" && hdr != tid {
			c.JSON(http.StatusForbidden, gin.H{"message": "X-Tenant-Id 与登录租户不一致"})
			c.Abort()
			return
		}
		if db == nil {
			c.Next()
			return
		}
		uid := UserID(c)
		if IsImpersonating(c) {
			if ResourceOperator(c) {
				c.Next()
				return
			}
			ok, err := db.UserIsPlatformAdmin(uid)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
				c.Abort()
				return
			}
			// 必须由 ResourceScope 先核验路由并设置工单范围，避免单独使用租户校验时扩大可见范围。
			_, scopedReview := c.Get(clientReviewOnlyKey)
			if !ok && !scopedReview {
				c.JSON(http.StatusForbidden, gin.H{"message": "无效的租户模式会话"})
				c.Abort()
				return
			}
			t, err := db.GetTenant(tid)
			if err != nil || t == nil || t.Status != store.TenantStatusActive {
				c.JSON(http.StatusForbidden, gin.H{"message": "租户不可用"})
				c.Abort()
				return
			}
			c.Next()
			return
		}
		ok, err := db.IsActiveTenantMember(tid, uid)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			c.Abort()
			return
		}
		if !ok {
			msg, code := tenantMemberDenied(c)
			c.JSON(http.StatusForbidden, gin.H{"message": msg, "code": code})
			c.Abort()
			return
		}
		c.Next()
	}
}

// RequireURN 校验当前用户是否拥有指定动作/页面 URN（租户上下文优先）。
// 平台审计（impersonate）会话按全局角色鉴权，避免 admin 非目标租户成员时菜单/写接口全空。
func RequireURN(db *store.DB, urn string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if db == nil || strings.TrimSpace(urn) == "" {
			c.Next()
			return
		}
		u, err := db.GetUserByUsername(Username(c))
		if err != nil || u == nil {
			c.JSON(http.StatusUnauthorized, gin.H{"message": "unauthorized"})
			c.Abort()
			return
		}
		if ResourceOperator(c) && store.ResourceOperatorURN(urn) {
			c.Next()
			return
		}
		var ok bool
		if store.IsPlatformURN(urn) || IsImpersonating(c) {
			ok, err = db.UserHasURN(u.ID, urn)
		} else {
			ok, err = db.UserHasURNInTenant(u.ID, TenantID(c), urn)
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			c.Abort()
			return
		}
		if !ok {
			label := db.PermissionLabel(urn)
			c.JSON(http.StatusForbidden, gin.H{
				"message":      "无操作权限，请联系管理员开通「" + label + "」",
				"required_urn": urn,
			})
			c.Abort()
			return
		}
		c.Next()
	}
}
