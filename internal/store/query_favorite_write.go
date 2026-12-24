package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrFavoriteConflict  = errors.New("收藏已在其他位置变更，请核对后再保存")
	ErrFavoriteName      = errors.New("同一数据库和环境已有同名收藏，请更换名称")
	ErrFavoriteAmbiguous = errors.New("有多条同名收藏，请打开要更新的收藏或更换名称")
)

// Operation 由处理器根据 HTTP 方法和操作类型确定，不接受客户端提供的用户或租户。
type FavoriteWrite struct {
	ID         string `json:"-"`
	Operation  string `json:"operation"`
	Version    string `json:"version"`
	Name       string `json:"name"`
	DatabaseID string `json:"database_id"`
	DBName     string `json:"db_name"`
	Env        string `json:"env"`
	SQL        string `json:"sql"`
}

func (s *favoriteSession) sameName(t favoriteTarget, name string, except string) ([]string, error) {
	args := append(s.ownerArgs(), t.ID, t.Name, t.Env, name, except)
	rows, err := s.query(`SELECT f.id FROM tbl_query_favorites f WHERE `+favoriteOwnerWhere+`
		AND f.database_id=? AND (f.db_name='' OR f.db_name=?) AND (f.env='' OR f.env=?)
		AND btrim(f.name, E' \t\r\n')=? AND f.id<>? LIMIT 2 FOR UPDATE`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// 仅「收藏」可更新同一目标上唯一的同名记录。另存为及改名不能覆盖其他 ID。
func resolveFavoriteID(w FavoriteWrite, ids []string) (string, error) {
	if len(ids) == 0 {
		return w.ID, nil
	}
	if w.Operation != "save" {
		return "", ErrFavoriteName
	}
	if len(ids) > 1 {
		return "", ErrFavoriteAmbiguous
	}
	return ids[0], nil
}

func (d *DB) WriteQueryFavorite(ctx context.Context, owner FavoriteOwner, w FavoriteWrite) (QueryFavorite, error) {
	return d.writeQueryFavorite(ctx, owner, w, "")
}

func (d *DB) writeQueryFavorite(ctx context.Context, owner FavoriteOwner, w FavoriteWrite, source string) (QueryFavorite, error) {
	var out QueryFavorite
	err := d.withFavorite(ctx, owner, true, func(s *favoriteSession) error {
		dbID := w.DatabaseID
		if w.ID != "" {
			id, err := s.targetID(w.ID)
			if err != nil {
				return err
			}
			if dbID != "" && dbID != id {
				return ErrFavoriteTarget
			}
			dbID = id
		}
		if dbID == "" {
			return ErrFavoriteTarget
		}
		targets, err := s.targets(dbID)
		if err != nil {
			return err
		}
		if len(targets) != 1 || targets[0].ID != dbID {
			return ErrFavoriteTarget
		}
		t := targets[0]
		if (w.DBName != "" && w.DBName != t.Name) || (w.Env != "" && w.Env != t.Env) {
			return ErrFavoriteTarget
		}
		if source != "" {
			// 与所有收藏写入共用本人事务锁。核对后在其他设备新增或改名也不能覆盖。
			existing, err := s.existingLocalIDs([]string{source})
			if err != nil {
				return err
			}
			if len(existing) != 0 {
				return ErrFavoriteConflict
			}
		}
		// 旧客户端没有 operation，沿用指定 ID 更新或创建的接口约定。
		if w.Operation == "save" || w.Operation == "saveas" || w.Operation == "rename" {
			ids, err := s.sameName(t, w.Name, w.ID)
			if err != nil {
				return err
			}
			w.ID, err = resolveFavoriteID(w, ids)
			if err != nil {
				return err
			}
		}
		out = QueryFavorite{ID: w.ID, UserID: owner.UserID, TenantID: owner.TenantID, Username: owner.Username,
			DatabaseID: t.ID, DBName: t.Name, Env: t.Env, Name: w.Name, SQL: w.SQL, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
		if w.ID == "" {
			if w.Operation != "" && w.Operation != "save" && w.Operation != "saveas" {
				return ErrFavoriteRequest
			}
			if source != "" {
				out.ID = localFavoriteID(owner, source)
			} else {
				out.ID = uuid.NewString()
			}
			out.CreatedAt = out.UpdatedAt
			return s.row(`INSERT INTO tbl_query_favorites(id,tenant_id,user_id,username,name,database_id,db_name,env,sql_text,created_at,updated_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?) RETURNING xmin::text`, out.ID, owner.TenantID, owner.UserID, owner.Username, w.Name,
				t.ID, t.Name, t.Env, w.SQL, out.CreatedAt, out.UpdatedAt).Scan(&out.Version)
		}
		return s.change(w, &out)
	})
	return out, err
}

func (s *favoriteSession) change(w FavoriteWrite, out *QueryFavorite) error {
	where := ` WHERE f.id=? AND ` + favoriteOwnerWhere + `
		AND f.database_id=? AND (f.db_name='' OR f.db_name=?) AND (f.env='' OR f.env=?)`
	args := append([]any{w.ID}, s.ownerArgs()...)
	args = append(args, out.DatabaseID, out.DBName, out.Env)
	var version string
	if err := s.row("SELECT f.xmin::text FROM tbl_query_favorites f"+where+" FOR UPDATE", args...).Scan(&version); err != nil {
		return err
	}
	if w.Version != "" && w.Version != version {
		return ErrFavoriteConflict
	}
	if w.Operation == "delete" {
		return s.row("DELETE FROM tbl_query_favorites f"+where+" RETURNING f.id", args...).Scan(&out.ID)
	}
	fields := "updated_at=?"
	values := []any{out.UpdatedAt}
	// 更新正文不使用可能过期的列表名称。旧版 PUT 仍支持同时改名。
	if w.Operation != "update" {
		fields += ", name=?"
		values = append(values, w.Name)
	}
	if w.Operation != "rename" {
		if strings.TrimSpace(w.SQL) == "" {
			return ErrFavoriteRequest
		}
		fields += ", sql_text=?, db_name=?, env=?"
		values = append(values, w.SQL, out.DBName, out.Env)
	}
	return s.row("UPDATE tbl_query_favorites f SET "+fields+where+" RETURNING f.xmin::text,f.created_at,f.name",
		append(values, args...)...).Scan(&out.Version, &out.CreatedAt, &out.Name)
}
