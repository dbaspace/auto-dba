package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// UnavailableFavorite 只作本人识别用，与可打开、可写入的 FavoritePreview 分离。
type UnavailableFavorite struct {
	DisplayName string `json:"display_name"`
	UpdatedAt   string `json:"updated_at"`
	Ref         string `json:"ref"`
	Reason      string `json:"reason"`
}

// 仅用于本人查看。没有可执行的目标、收藏主键或写入版本。
type UnavailableFavoriteDetail struct {
	UnavailableFavorite
	SQL string `json:"sql"`
}

// ReadUnavailableFavorite 只认当前租户和非空用户 ID，不沿用旧收藏的用户名兜底。
// ref 和时间仅定位一条记录，不能替代登录态或用来操作数据库。
func (d *DB) ReadUnavailableFavorite(ctx context.Context, owner FavoriteOwner, ref, updatedAt string) (UnavailableFavoriteDetail, error) {
	var detail UnavailableFavoriteDetail
	if !favoriteRefPattern.MatchString(ref) || len(updatedAt) > 128 {
		return detail, ErrFavoriteRequest
	}
	var dbID, dbName, env string
	err := d.withFavorite(ctx, owner, false, func(s *favoriteSession) error {
		rows, err := s.query(`SELECT f.name,f.database_id,f.db_name,f.env,f.sql_text
			FROM tbl_query_favorites f JOIN tbl_users u ON u.id=f.user_id
			WHERE f.tenant_id=? AND f.user_id=? AND f.user_id<>'' AND f.updated_at=?
			AND `+favoriteRefSQL+`=? AND u.username=? AND COALESCE(u.login_disabled,0)=0
			AND COALESCE(u.failed_login_count,0)<? AND COALESCE(u.locked_at,'')='' LIMIT 2`,
			owner.TenantID, owner.UserID, updatedAt, ref, owner.Username, MaxFailedLogins)
		if err != nil {
			return err
		}
		defer rows.Close()
		var name string
		found := false
		for rows.Next() {
			if found {
				return sql.ErrNoRows
			}
			if err := rows.Scan(&name, &dbID, &dbName, &env, &detail.SQL); err != nil {
				return err
			}
			found = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !found {
			return sql.ErrNoRows
		}
		detail.Ref, detail.UpdatedAt = ref, updatedAt
		detail.DisplayName = favoriteDisplayName(name, dbName, ref)
		return nil
	})
	if err != nil {
		return UnavailableFavoriteDetail{}, err
	}
	if dbID == "" {
		detail.Reason = "unbound"
		return detail, nil
	}

	// 单独复核原绑定，目录查询故障不能回滚已成功的本人正文读取。
	// 只查平台授权目录，不连接目标库。
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = d.withFavorite(check, owner, false, func(s *favoriteSession) error {
		targets, err := s.targets(dbID)
		if err != nil {
			return err
		}
		detail.Reason = "inaccessible"
		for _, target := range targets {
			if target.ID != dbID {
				continue
			}
			detail.Reason = "registration_changed"
			if (dbName == "" || dbName == target.Name) && (env == "" || env == target.Env) {
				detail.Reason = "restored"
			}
			break
		}
		return nil
	})
	if ctx.Err() != nil {
		return UnavailableFavoriteDetail{}, ctx.Err()
	}
	if errors.Is(err, ErrFavoriteTarget) {
		return UnavailableFavoriteDetail{}, err
	}
	if err != nil {
		detail.Reason = "catalog_error"
	}
	return detail, nil
}

const unavailablePageSize = 20

// 收藏主键为随机 UUID。仅返回其摘要，续页时在本租户、本账号和同一时间内定位原排序键。
const favoriteRefSQL = `encode(sha256(convert_to(f.id,'UTF8')),'hex')`

var favoriteRefPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var sensitiveFavoriteName = regexp.MustCompile(`(?i)[\r\n]|://|@\S+|:\d{2,5}\b` +
	`|\b(?:host|port|user(?:name)?|password|passwd|pwd|token|secret|dbname|database|server|dsn)\s*[:=]` +
	`|\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b|\b\d{1,3}(?:\.\d{1,3}){3}\b` +
	`|\b(?:select|insert|update|delete|replace|merge|with|create|alter|drop|truncate|grant|revoke|show|describe|explain|call|exec(?:ute)?|copy|use|set)\b[\s*(\x60"'/;]`)

func favoriteDisplayName(name, dbName, ref string) string {
	name = strings.TrimSpace(name)
	if name == "" || name == "未命名" || strings.EqualFold(name, strings.TrimSpace(dbName)) || sensitiveFavoriteName.MatchString(name) {
		return "收藏 #" + ref[:8]
	}
	return name
}

func (s *favoriteSession) unavailablePage(scope string, targets []favoriteTarget, key favoriteCursor, result *FavoriteResult) error {
	q := `SELECT ` + favoriteRefSQL + `,f.name,f.updated_at,f.database_id,f.db_name
		FROM tbl_query_favorites f LEFT` + favoriteJoin + ` AND ` + favoriteUnavailable
	args := append([]any{scope}, s.ownerArgs()...)
	if key.Ref != "" {
		q += ` AND (f.updated_at,f.id)<(
			SELECT f.updated_at,f.id FROM tbl_query_favorites f
			WHERE f.tenant_id=? AND f.user_id=? AND f.updated_at=? AND ` + favoriteRefSQL + `=?)`
		args = append(args, s.TenantID, s.UserID, key.UpdatedAt, key.Ref)
	}
	q += ` ORDER BY f.updated_at DESC,f.id DESC LIMIT ?`
	rows, err := s.query(q, append(args, unavailablePageSize+1)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	known := make(map[string]bool, len(targets))
	for _, target := range targets {
		known[target.ID] = true
	}
	for rows.Next() {
		if len(result.UnavailableItems) == unavailablePageSize {
			last := result.UnavailableItems[unavailablePageSize-1]
			raw, err := json.Marshal(favoriteCursor{UpdatedAt: last.UpdatedAt, Ref: last.Ref})
			if err != nil {
				return err
			}
			result.UnavailableNextCursor = base64.RawURLEncoding.EncodeToString(raw)
			continue
		}
		var item UnavailableFavorite
		var name, dbID, dbName string
		if err := rows.Scan(&item.Ref, &name, &item.UpdatedAt, &dbID, &dbName); err != nil {
			return err
		}
		item.DisplayName = favoriteDisplayName(name, dbName, item.Ref)
		switch {
		case dbID == "":
			item.Reason = "unbound"
		case known[dbID]:
			item.Reason = "registration_changed"
		default:
			item.Reason = "inaccessible"
		}
		result.UnavailableItems = append(result.UnavailableItems, item)
	}
	return rows.Err()
}
