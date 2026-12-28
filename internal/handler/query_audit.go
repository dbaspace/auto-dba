package handler

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

// time.Parse 也接受小数秒和部分越界的时区偏移。列表只接收带时区的整秒时间。
var queryAuditSecond = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func queryAuditTimeRange(from, to string) (string, string, error) {
	bounds := [2]string{strings.TrimSpace(from), strings.TrimSpace(to)}
	for i, s := range bounds {
		if s == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil || !queryAuditSecond.MatchString(s) || t.UTC().Year() < 0 || t.UTC().Year() > 9999 {
			return "", "", errors.New("请使用带时区的 RFC 3339 整秒时间，例如 2026-12-28T09:50:44Z")
		}
		// created_at 为 UTC 整秒文本，统一格式后才能按字符串顺序比较。
		bounds[i] = t.UTC().Format(time.RFC3339)
	}
	if bounds[0] != "" && bounds[1] != "" && bounds[0] > bounds[1] {
		return "", "", errors.New("开始时间不能晚于结束时间")
	}
	return bounds[0], bounds[1], nil
}

func recordQueryAudit(st *store.DB, c *gin.Context, it *store.QueryAudit) {
	if st == nil || it == nil {
		return
	}
	it.Username = middleware.Username(c)
	it.UserID = middleware.UserID(c)
	if u, err := st.GetUserByUsername(it.Username); err == nil && u != nil {
		if it.UserID == "" {
			it.UserID = u.ID
		}
		it.DisplayName = u.DisplayName
	}
	it.TenantID = middleware.TenantID(c)
	if middleware.IsPATAuth(c) {
		if t := strings.TrimSpace(c.GetString(middleware.CtxPATDataTenant)); t != "" {
			it.TenantID = t
		}
	}
	it.IP = clientLoginIP(c)
	it.UserAgent = c.Request.UserAgent()
	if it.ClientType == "" {
		it.ClientType = middleware.ClientType(c)
	}
	if it.TokenID == "" {
		it.TokenID = middleware.TokenID(c)
	}
	if err := st.CreateQueryAudit(it); err != nil {
		log.Printf("query audit: %v", err)
	}
}

func fillInstanceAudit(it *store.QueryAudit, inst *store.Instance) {
	if it == nil || inst == nil {
		return
	}
	it.InstanceID = inst.ID
	it.InstanceName = strings.TrimSpace(inst.Name)
	if it.InstanceName == "" {
		it.InstanceName = strings.TrimSpace(inst.DomainName)
	}
	if it.InstanceName == "" {
		it.InstanceName = strings.TrimSpace(inst.Host)
	}
	it.DBType = inst.DBType
}

func requireAdminViewer(st *store.DB, c *gin.Context, denyMsg string) bool {
	if st == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "unauthorized"})
		return false
	}
	u, err := st.GetUserByUsername(middleware.Username(c))
	if err != nil || u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "unauthorized"})
		return false
	}
	ok, err := st.UserIsAdmin(u.ID)
	if err != nil || !ok {
		c.JSON(http.StatusForbidden, gin.H{"message": denyMsg})
		return false
	}
	return true
}
