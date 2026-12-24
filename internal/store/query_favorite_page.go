package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type FavoriteOwner struct {
	TenantID, UserID, Username, Role string
}

type FavoriteSearch struct {
	Mode               string   `json:"mode"`
	Keyword            string   `json:"keyword"`
	Cursor             string   `json:"cursor"`
	Limit              int      `json:"limit"`
	ID                 string   `json:"id"`
	BoundIDs           []string `json:"bound_ids"`
	IncludeUnavailable bool     `json:"include_unavailable"`
}

type FavoritePreview struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DatabaseID string `json:"database_id"`
	DBName     string `json:"db_name"`
	Env        string `json:"env"`
	UpdatedAt  string `json:"updated_at"`
	Version    string `json:"version"`
	Preview    string `json:"sql_preview,omitempty"`
	SQL        string `json:"sql,omitempty"`
}

type FavoriteCounts struct {
	Saved       int `json:"saved"`
	Available   int `json:"available"`
	Unavailable int `json:"unavailable"`
	Matched     int `json:"matched"`
}

type FavoriteResult struct {
	UserID                string                `json:"user_id"`
	TenantID              string                `json:"tenant_id"`
	Data                  []FavoritePreview     `json:"data"`
	Bindings              []FavoritePreview     `json:"bindings,omitempty"`
	NextCursor            string                `json:"next_cursor,omitempty"`
	Counts                *FavoriteCounts       `json:"counts,omitempty"`
	UnavailableItems      []UnavailableFavorite `json:"unavailable_items,omitempty"`
	UnavailableNextCursor string                `json:"unavailable_next_cursor,omitempty"`
	CanViewUnavailable    bool                  `json:"can_view_unavailable,omitempty"`
}

var ErrFavoriteRequest = errors.New("收藏查询参数无效")
var ErrFavoriteTarget = errors.New("当前数据库不可用或未授权")

type favoriteCursor struct {
	UpdatedAt string
	ID        string `json:",omitempty"`
	Ref       string `json:",omitempty"`
}

func (r FavoriteSearch) validate() (favoriteCursor, error) {
	var key favoriteCursor
	if r.Mode != "summary" && r.Mode != "detail" && r.Mode != "page" && r.Mode != "" && r.Mode != "unavailable" ||
		r.Mode == "unavailable" && (r.Cursor == "" || len(r.BoundIDs) > 0 || r.Keyword != "" || r.ID != "") ||
		r.Mode == "detail" && strings.TrimSpace(r.ID) == "" || len(r.BoundIDs) > 100 ||
		r.Limit < 0 || r.Limit > 100 || len(r.Cursor) > 1024 {
		return key, ErrFavoriteRequest
	}
	if r.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(r.Cursor)
		if err != nil || json.Unmarshal(b, &key) != nil {
			return key, ErrFavoriteRequest
		}
		if r.Mode == "unavailable" {
			if key.ID != "" || !favoriteRefPattern.MatchString(key.Ref) {
				return key, ErrFavoriteRequest
			}
		} else if key.ID == "" || key.Ref != "" {
			return key, ErrFavoriteRequest
		}
	}
	return key, nil
}

// 每次读请求使用同一个权限快照。写请求先串行化本人的操作，再读取最新记录。
type favoriteSession struct {
	FavoriteOwner
	ctx         context.Context
	tx          *sql.Tx
	db          *DB
	viewer      Viewer
	userCreated string
}

func (d *DB) withFavorite(ctx context.Context, owner FavoriteOwner, write bool, fn func(*favoriteSession) error) error {
	if owner.TenantID == "" || owner.UserID == "" || owner.Username == "" {
		return ErrFavoriteTarget
	}
	d.mu.RLock()
	db := d.db
	d.mu.RUnlock()
	if db == nil {
		return errors.New("db not open")
	}
	// 短于网页请求的 30 秒超时，覆盖连接池排队、权限检查和同账号写锁等待。
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	opts := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	if write {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if write {
		if _, err = tx.ExecContext(ctx, d.rewrite(`SELECT pg_advisory_xact_lock(hashtext(?),hashtext(?))`), "favorites:"+owner.TenantID, owner.UserID); err != nil {
			return err
		}
	}
	s := &favoriteSession{FavoriteOwner: owner, ctx: ctx, tx: tx, db: d}
	if err = s.loadViewer(); err != nil {
		return err
	}
	if err = fn(s); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *favoriteSession) query(q string, args ...any) (*sql.Rows, error) {
	return s.tx.QueryContext(s.ctx, s.db.rewrite(q), args...)
}

func (s *favoriteSession) row(q string, args ...any) *sql.Row {
	return s.tx.QueryRowContext(s.ctx, s.db.rewrite(q), args...)
}

// 与 ViewerOfInTenant 保持相同的主角色回退和租户成员规则，只读取授权所需字段。
// 同时核对账号 ID 和登录名，拒绝旧令牌借同名新账号读取历史收藏。
func (s *favoriteSession) loadViewer() error {
	rows, err := s.query(`SELECT u.role,COALESCE(u.role_id,''),u.created_at,COALESCE(m.role_ids,''),COALESCE(r.code,'')
		FROM tbl_users u
		LEFT JOIN tbl_tenant_members m ON m.user_id=u.id AND m.tenant_id=? AND m.status=?
		LEFT JOIN tbl_user_roles ur ON ur.user_id=u.id
		LEFT JOIN tbl_roles r ON r.id=COALESCE(ur.role_id,u.role_id)
		WHERE u.id=? AND u.username=?`, s.TenantID, MemberStatusActive, s.UserID, s.Username)
	if err != nil {
		return err
	}
	defer rows.Close()
	var found bool
	v := Viewer{Username: s.Username, Privileged: isPrivilegedRole(s.Role)}
	for rows.Next() {
		var role, ids, code string
		if err := rows.Scan(&role, &v.RoleID, &s.userCreated, &ids, &code); err != nil {
			return err
		}
		found = true
		v.Privileged = v.Privileged || isPrivilegedRole(role) || isPrivilegedRole(code)
		v.RoleIDs = decodeRoleIDs(ids)
		if len(v.RoleIDs) > 0 {
			v.RoleID = v.RoleIDs[0]
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !found {
		return ErrFavoriteTarget
	}
	s.viewer = v
	return nil
}

// 有用户 ID 的记录跟随账号。历史空 ID 兼容同名用户，但排除早于当前账号的记录。
const favoriteOwnerWhere = `f.tenant_id=? AND (f.user_id=? OR
	(f.user_id='' AND f.username=? AND (f.created_at='' OR f.created_at>=?)))`

func (s *favoriteSession) ownerArgs() []any {
	return []any{s.TenantID, s.UserID, s.Username, s.userCreated}
}

type favoriteTarget struct {
	ID   string `json:"id"`
	Name string `json:"db_name"`
	Env  string `json:"env"`
}

// 复用目录的授权 SQL 和匹配逻辑。共享实例的归属判断仍覆盖全部兄弟库。
// 仅对收藏引用的库做目录展开，详情和写入则只查单库。
func (s *favoriteSession) targets(dbID string) ([]favoriteTarget, error) {
	owned := catalogSelect + `, '', '', '' FROM tbl_databases d
		JOIN tbl_instances i ON i.id=d.instance_id WHERE d.tenant_id=?` + catalogEngineSQL
	args := []any{s.TenantID}
	if dbID != "" {
		owned += " AND d.id=?"
		args = append(args, dbID)
	}
	grants, grantArgs := browserGrantQuery(s.TenantID, s.UserID, time.Now().UTC().Format(time.RFC3339), dbID)
	args = append(args, grantArgs...)
	q := owned + " UNION ALL " + grants
	if dbID == "" {
		q = `WITH relevant AS (SELECT DISTINCT f.database_id FROM tbl_query_favorites f WHERE ` + favoriteOwnerWhere + `)
			SELECT c.* FROM (` + q + `) AS c(db_id) JOIN relevant ON relevant.database_id=c.db_id`
		args = append(s.ownerArgs(), args...)
	}
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	list, err := readCatalogRows(rows)
	if err != nil {
		return nil, err
	}
	targets := make([]favoriteTarget, 0, len(list))
	seen := make(map[string]bool)
	for _, row := range list {
		if row.db.ID == "" || seen[row.db.ID] || queryCatalogExcludedEngine(row.inst.DBType) ||
			(row.grantKind == "" && !row.db.VisibleTo(s.viewer)) {
			continue
		}
		seen[row.db.ID] = true
		env := row.environment()
		if env == "" {
			env = "未分组"
		}
		targets = append(targets, favoriteTarget{row.db.ID, row.db.DBName, env})
	}
	return targets, nil
}

func (s *favoriteSession) targetID(id string) (string, error) {
	var dbID string
	err := s.row("SELECT f.database_id FROM tbl_query_favorites f WHERE f.id=? AND "+favoriteOwnerWhere, append([]any{id}, s.ownerArgs()...)...).Scan(&dbID)
	if err == nil && dbID == "" {
		err = sql.ErrNoRows
	}
	return dbID, err
}

// 把已去重的授权目标作为一个绑定参数传入，避免每个目标产生一组占位符。
const favoriteJoin = ` JOIN jsonb_to_recordset(?::jsonb) AS a(id text,db_name text,env text)
	ON a.id=f.database_id AND (f.db_name='' OR f.db_name=a.db_name)
	AND (f.env='' OR f.env=a.env) WHERE ` + favoriteOwnerWhere

const favoriteColumns = `f.id,f.name,f.database_id,a.db_name,a.env,f.updated_at,f.xmin::text`

// 未匹配到可用库时，绝不能靠同名登录账号认领历史记录。
const favoriteUnavailable = `a.id IS NULL AND f.user_id<>''`

func favoriteKeywordCondition(keyword string) (string, []any) {
	if keyword == "" {
		return "TRUE", nil
	}
	return "strpos(lower(f.name || ' ' || f.sql_text),lower(?::text))>0", []any{keyword}
}

func (s *favoriteSession) counts(scope string, keyword string) (*FavoriteCounts, error) {
	match, params := favoriteKeywordCondition(keyword)
	q := `SELECT count(*) FILTER(WHERE a.id IS NOT NULL),
		count(*) FILTER(WHERE ` + favoriteUnavailable + `),
		count(*) FILTER(WHERE a.id IS NOT NULL AND ` + match + `)
		FROM tbl_query_favorites f LEFT` + favoriteJoin
	args := append(append(params, scope), s.ownerArgs()...)
	var c FavoriteCounts
	if err := s.row(q, args...).Scan(&c.Available, &c.Unavailable, &c.Matched); err != nil {
		return nil, err
	}
	c.Saved = c.Available + c.Unavailable
	return &c, nil
}

func (s *favoriteSession) readItems(scope, field, filter string, params ...any) ([]FavoritePreview, error) {
	q := "SELECT " + favoriteColumns + "," + field + " FROM tbl_query_favorites f" + favoriteJoin + filter
	args := append([]any{scope}, s.ownerArgs()...)
	rows, err := s.query(q, append(args, params...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FavoritePreview{}
	for rows.Next() {
		var item FavoritePreview
		if err := rows.Scan(&item.ID, &item.Name, &item.DatabaseID, &item.DBName, &item.Env, &item.UpdatedAt, &item.Version, &item.Preview); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *favoriteSession) page(scope string, r FavoriteSearch, key favoriteCursor, result *FavoriteResult) error {
	if r.Limit == 0 {
		r.Limit = 50
	}
	match, args := favoriteKeywordCondition(r.Keyword)
	filter := " AND " + match
	if key.ID != "" {
		filter += " AND (f.updated_at,f.id)<(?,?)"
		args = append(args, key.UpdatedAt, key.ID)
	}
	filter += " ORDER BY f.updated_at DESC,f.id DESC LIMIT ?"
	items, err := s.readItems(scope, "left(f.sql_text,160)", filter, append(args, r.Limit+1)...)
	if err != nil {
		return err
	}
	if len(items) > r.Limit {
		items = items[:r.Limit]
		last := items[len(items)-1]
		b, err := json.Marshal(favoriteCursor{UpdatedAt: last.UpdatedAt, ID: last.ID})
		if err != nil {
			return err
		}
		result.NextCursor = base64.RawURLEncoding.EncodeToString(b)
	}
	result.Data = items
	return nil
}

func (d *DB) SearchQueryFavorites(ctx context.Context, owner FavoriteOwner, req FavoriteSearch) (FavoriteResult, error) {
	result := FavoriteResult{UserID: owner.UserID, TenantID: owner.TenantID, Data: []FavoritePreview{}}
	key, err := req.validate()
	if err != nil {
		return result, err
	}
	req.Keyword = strings.TrimSpace(req.Keyword)
	err = d.withFavorite(ctx, owner, false, func(s *favoriteSession) error {
		var dbID string
		if req.Mode == "detail" {
			id, err := s.targetID(req.ID)
			if err != nil {
				return err
			}
			dbID = id
		}
		targets, err := s.targets(dbID)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(targets)
		if err != nil {
			return err
		}
		scope := string(raw)
		if req.Mode == "detail" {
			items, err := s.readItems(scope, "f.sql_text", " AND f.id=?", req.ID)
			if err != nil {
				return err
			}
			if len(items) != 1 {
				return sql.ErrNoRows
			}
			items[0].SQL, items[0].Preview = items[0].Preview, ""
			result.Data = items
			return nil
		}
		switch req.Mode {
		case "unavailable":
			return s.unavailablePage(scope, targets, key, &result)
		case "summary":
			result.Counts, err = s.counts(scope, req.Keyword)
			if err == nil && req.IncludeUnavailable && result.Counts.Unavailable > 0 {
				err = s.unavailablePage(scope, targets, favoriteCursor{}, &result)
			}
		default:
			err = s.page(scope, req, key, &result)
		}
		if err != nil {
			return err
		}
		if len(req.BoundIDs) > 0 {
			ids, err := json.Marshal(req.BoundIDs)
			if err != nil {
				return err
			}
			result.Bindings, err = s.readItems(scope, "''", " AND f.id IN (SELECT jsonb_array_elements_text(?::jsonb))", string(ids))
			return err
		}
		return nil
	})
	return result, err
}
