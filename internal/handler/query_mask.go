package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/colmask"
	"auto-dba/internal/dbprobe"
	"auto-dba/internal/store"
)

const ArgQueryDataMaskColumns = "query_data_mask_columns"

const queryMaskArgMessage = "请到配置中心 → 基础设置 → 敏感数据脱敏 修改"

type queryMaskConfig struct {
	Enabled bool     `json:"enabled"`
	Columns []string `json:"columns"`
}

// applyQueryDataMask 按 query_data_mask_columns 对结果列脱敏。开关关闭或未配置时不改动。
func applyQueryDataMask(st *store.DB, res *dbprobe.QueryResult) {
	if st == nil || res == nil || len(res.Columns) == 0 || len(res.Rows) == 0 {
		return
	}
	raw, err := st.GetGlobalArg(ArgQueryDataMaskColumns)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	maskQueryResult(raw, res)
}

func maskQueryResult(raw string, res *dbprobe.QueryResult) {
	cfg := loadQueryMask(raw)
	if !cfg.Enabled || len(cfg.Columns) == 0 || res == nil {
		return
	}
	colmask.Apply(res, cfg.Columns)
}

// configuredMaskColumns 返回已配置的脱敏列。开关关闭时 PAT 仍按这些列名拒绝明文。
func configuredMaskColumns(st *store.DB) []string {
	if st == nil {
		return nil
	}
	raw, err := st.GetGlobalArg(ArgQueryDataMaskColumns)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	return loadQueryMask(raw).Columns
}

func loadQueryMask(raw string) queryMaskConfig {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return queryMaskConfig{}
	}
	if strings.HasPrefix(raw, "{") {
		var cfg queryMaskConfig
		if json.Unmarshal([]byte(raw), &cfg) == nil {
			cfg.Columns = normalizeMaskColumns(cfg.Columns)
			return cfg
		}
	}
	cols := normalizeMaskColumns([]string{raw})
	return queryMaskConfig{Enabled: len(cols) > 0, Columns: cols}
}

func normalizeMaskColumns(parts []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, part := range parts {
		for _, p := range splitMaskColumn(part) {
			key := strings.ToLower(p)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, p)
		}
	}
	return out
}

func splitMaskColumn(raw string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '，' || r == '；'
	}) {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (h *GlobalArgHandler) GetQueryMask(c *gin.Context) {
	raw := ""
	if h != nil && h.Store != nil {
		v, err := h.Store.GetGlobalArg(ArgQueryDataMaskColumns)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		raw = v
	}
	cfg := loadQueryMask(raw)
	if cfg.Columns == nil {
		cfg.Columns = []string{}
	}
	c.JSON(http.StatusOK, gin.H{"data": cfg})
}

func (h *GlobalArgHandler) PutQueryMask(c *gin.Context) {
	var req queryMaskConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储不可用"})
		return
	}
	cfg := queryMaskConfig{Enabled: req.Enabled, Columns: normalizeMaskColumns(req.Columns)}
	if cfg.Columns == nil {
		cfg.Columns = []string{}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if err := h.Store.SetGlobalArg(ArgQueryDataMaskColumns, string(b), "查询结果脱敏列名与开关，在配置中心「敏感数据脱敏」维护"); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": cfg})
}
