package store

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
)

// 不直接用客户端提供的编号创建主键。相同账号、租户和来源在不同浏览器生成相同的编号，
// 即使服务端后来改名，也能识别已保存的副本。
func localFavoriteID(owner FavoriteOwner, source string) string {
	key := strings.Join([]string{"query-favorite", owner.TenantID, owner.UserID, source}, "\x00")
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)).String()
}

func validLocalID(id string) bool {
	return strings.TrimSpace(id) != "" && len(id) <= 128 && !strings.ContainsRune(id, 0)
}

// 查询本人名下的原记录和已恢复副本，不受列表分页、搜索或当前库授权过滤。
// 返回值只包含客户端提供过的编号，不返回库信息、名称或 SQL。
func (s *favoriteSession) existingLocalIDs(ids []string) ([]string, error) {
	keys := make([]string, 0, len(ids)*2)
	for _, id := range ids {
		copyID := localFavoriteID(s.FavoriteOwner, id)
		keys = append(keys, id, copyID)
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := s.query(`SELECT f.id FROM tbl_query_favorites f WHERE `+favoriteOwnerWhere+
		` AND f.id IN (SELECT jsonb_array_elements_text(?::jsonb))`, append(s.ownerArgs(), string(raw))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := make(map[string]bool, len(ids))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		found[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []string{}
	for i, id := range ids {
		if found[id] || found[keys[2*i+1]] {
			out = append(out, id)
		}
	}
	return out, nil
}

func (d *DB) CheckLocalFavorites(ctx context.Context, owner FavoriteOwner, ids []string) ([]string, error) {
	if len(ids) == 0 || len(ids) > 200 {
		return nil, ErrFavoriteRequest
	}
	for _, id := range ids {
		if !validLocalID(id) {
			return nil, ErrFavoriteRequest
		}
	}
	var existing []string
	err := d.withFavorite(ctx, owner, false, func(s *favoriteSession) error {
		var err error
		existing, err = s.existingLocalIDs(ids)
		return err
	})
	return existing, err
}

// SaveLocalFavorite 只从已确认的“收藏”表单新增，不接受原主键、版本或覆盖操作。
func (d *DB) SaveLocalFavorite(ctx context.Context, owner FavoriteOwner, source string, w FavoriteWrite) (QueryFavorite, error) {
	if !validLocalID(source) || w.ID != "" || w.Operation != "" || w.Version != "" ||
		w.Name == "" || strings.TrimSpace(w.SQL) == "" || w.DatabaseID == "" || w.DBName == "" || w.Env == "" {
		return QueryFavorite{}, ErrFavoriteRequest
	}
	w.Operation = "saveas"
	return d.writeQueryFavorite(ctx, owner, w, source)
}
