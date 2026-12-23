package handler

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/errgroup"

	"auto-dba/internal/colmask"
	"auto-dba/internal/dbprobe"
	kquery "auto-dba/internal/kafka"
	"auto-dba/internal/middleware"
	"auto-dba/internal/nodecheck"
	"auto-dba/internal/redisquery"
	"auto-dba/internal/secret"
	"auto-dba/internal/store"
)

const batchApproverConcurrency = 8

type InstanceHandler struct {
	Store  *store.DB
	Secret string
}

func normalizeInstanceCloud(it *store.Instance) error {
	if it == nil {
		return nil
	}
	vendor := strings.ToLower(strings.TrimSpace(it.CloudVendor))
	switch vendor {
	case "", "self", "selfhosted":
		it.CloudVendor = ""
	case "tencent", "aliyun", "huawei", "aws":
		it.CloudVendor = vendor
	default:
		return fmt.Errorf("云厂商仅支持 tencent / aliyun / huawei / aws")
	}
	it.CloudInstanceID = strings.TrimSpace(it.CloudInstanceID)
	it.CloudRegion = strings.TrimSpace(it.CloudRegion)
	dbType := strings.ToLower(strings.TrimSpace(it.DBType))
	if it.CloudVendor != "" && (dbType == "postgres" || dbType == "postgresql") {
		if it.CloudInstanceID == "" {
			return fmt.Errorf("云实例须填写云实例 ID，用于从云平台下载 WAL")
		}
		if it.CloudRegion == "" {
			return fmt.Errorf("云实例须填写云 Region，如 ap-guangzhou")
		}
	}
	return nil
}

func cloudAccountTenantOK(instanceTenant, accountTenant string) bool {
	instanceTenant = strings.TrimSpace(instanceTenant)
	accountTenant = strings.TrimSpace(accountTenant)
	if instanceTenant == "" || accountTenant == "" || instanceTenant == accountTenant {
		return true
	}
	return accountTenant == store.DefaultTenantID
}

func (h *InstanceHandler) checkCloudAccountBind(c *gin.Context, it *store.Instance) error {
	if it == nil || strings.TrimSpace(it.CloudAccountID) == "" {
		return nil
	}
	acc, err := h.Store.GetCloudAccount(it.CloudAccountID)
	if err != nil {
		return err
	}
	if acc == nil || !cloudAccountTenantOK(it.TenantID, acc.TenantID) {
		return fmt.Errorf("云账号不存在或不属于当前租户")
	}
	if it.CloudVendor != "" && acc.Vendor != it.CloudVendor {
		return fmt.Errorf("云账号厂商与实例不一致")
	}
	user, err := h.Store.GetUserByUsername(middleware.Username(c))
	if err != nil {
		return err
	}
	if user == nil {
		return fmt.Errorf("当前用户未绑定该云账号")
	}
	ok, err := h.Store.UserBoundToCloudAccount(acc.ID, user.ID)
	if err != nil {
		return err
	}
	if !ok && !middleware.IsAdminRole(middleware.Role(c)) {
		return fmt.Errorf("当前用户未绑定该云账号")
	}
	if it.CloudVendor == "" {
		it.CloudVendor = acc.Vendor
	}
	return nil
}

func instanceNeedsPassword(dbType string) bool {
	switch strings.ToLower(strings.TrimSpace(dbType)) {
	case "mysql", "postgres", "postgresql", "tidb", "starrocks":
		return true
	default:
		return false
	}
}

func redactInstance(it *store.Instance) {
	if it == nil {
		return
	}
	it.PasswordSet = strings.TrimSpace(it.Password) != ""
	it.Password = ""
}

func redactInstanceCopy(it store.Instance) store.Instance {
	redactInstance(&it)
	return it
}

func (h *InstanceHandler) tenantNameMap() map[string]string {
	out := map[string]string{}
	list, err := h.Store.ListTenants()
	if err != nil {
		return out
	}
	for _, t := range list {
		out[t.ID] = t.Name
		if t.Name == "" {
			out[t.ID] = t.Code
		}
	}
	return out
}

func (h *InstanceHandler) enrichInstanceTenants(list []store.Instance) {
	names := h.tenantNameMap()
	for i := range list {
		if n := names[list[i].TenantID]; n != "" {
			list[i].TenantName = n
		}
	}
}

func (h *InstanceHandler) loadInstance(c *gin.Context, id string) (*store.Instance, error) {
	return resolveInstanceInTenant(h.Store, c, id)
}

func (h *InstanceHandler) mergeHostedInstances(ctx context.Context, list []store.Instance, tid, dbType, q string) ([]store.Instance, error) {
	ids, err := h.Store.ListInstanceIDsForTenantDatabasesContext(ctx, tid)
	if err != nil {
		return list, err
	}
	return appendInstancesByIDsPage(ctx, h.Store, list, ids, dbType, q)
}

// mergeGrantedInstances 合并「被授库父实例」与 instance 级授权；应在 FilterVisible 之后调用，避免他租 private 被滤掉。
func (h *InstanceHandler) mergeGrantedInstances(ctx context.Context, list []store.Instance, tid, userID, dbType, q string) ([]store.Instance, error) {
	ids, err := grantedVisibleInstanceIDsContext(ctx, h.Store, tid, userID)
	if err != nil {
		return list, err
	}
	return appendInstancesByIDsPage(ctx, h.Store, list, ids, dbType, q)
}

func appendInstancesByIDs(db *store.DB, list []store.Instance, ids []string, dbType, q string) ([]store.Instance, error) {
	return appendInstancesByIDsContext(context.Background(), db, list, ids, dbType, q)
}

func appendInstancesByIDsContext(ctx context.Context, db *store.DB, list []store.Instance, ids []string, dbType, q string) ([]store.Instance, error) {
	return appendInstancesByIDsWith(ctx, db, list, ids, dbType, q, false)
}

func appendInstancesByIDsPage(ctx context.Context, db *store.DB, list []store.Instance, ids []string, dbType, q string) ([]store.Instance, error) {
	return appendInstancesByIDsWith(ctx, db, list, ids, dbType, q, true)
}

func appendInstancesByIDsWith(ctx context.Context, db *store.DB, list []store.Instance, ids []string, dbType, q string, page bool) ([]store.Instance, error) {
	seen := map[string]struct{}{}
	for i := range list {
		seen[list[i].ID] = struct{}{}
	}
	dbType = strings.TrimSpace(dbType)
	q = strings.ToLower(strings.TrimSpace(q))
	var found map[string]*store.Instance
	var err error
	if page {
		found, err = db.GetInstancesByIDsPageContext(ctx, ids)
	} else {
		found, err = db.GetInstancesByIDsContext(ctx, ids)
	}
	if err != nil {
		return list, err
	}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		it := found[id]
		if it == nil {
			continue
		}
		if dbType != "" && !strings.EqualFold(it.DBType, dbType) {
			continue
		}
		if q != "" {
			blob := strings.ToLower(it.Name + " " + it.DomainName + " " + it.Host)
			if !strings.Contains(blob, q) {
				continue
			}
		}
		seen[id] = struct{}{}
		list = append(list, *it)
	}
	return list, nil
}

// grantedVisibleInstanceIDs 被授 database 的父实例 + instance/domain 授权，
// 以及本租拥有、指向外租实例的域名（与 ListDatabasesViaInstanceAccess 对齐）。
func grantedVisibleInstanceIDs(db *store.DB, tid, userID string) ([]string, error) {
	return grantedVisibleInstanceIDsContext(context.Background(), db, tid, userID)
}

func grantedVisibleInstanceIDsContext(ctx context.Context, db *store.DB, tid, userID string) ([]string, error) {
	if db == nil {
		return nil, nil
	}
	seen := map[string]struct{}{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	extra, err := db.ListGrantedDatabasesContext(ctx, tid, userID, "", "")
	if err != nil {
		return nil, err
	}
	for i := range extra {
		add(extra[i].InstanceID)
	}
	gs, err := db.ListTenantGrantsToContext(ctx, tid, userID)
	if err != nil {
		return nil, err
	}
	var grantInstIDs, grantDomainIDs []string
	for _, g := range gs {
		switch g.ResourceType {
		case "instance":
			grantInstIDs = append(grantInstIDs, g.ResourceID)
		case "domain":
			grantDomainIDs = append(grantDomainIDs, g.ResourceID)
		}
	}
	grantInsts, err := db.GetInstancesByIDsContext(ctx, grantInstIDs)
	if err != nil {
		return nil, err
	}
	grantDomains, err := db.GetAccessDomainsByIDsContext(ctx, grantDomainIDs)
	if err != nil {
		return nil, err
	}
	for _, g := range gs {
		from := strings.TrimSpace(g.FromTenantID)
		switch g.ResourceType {
		case "instance":
			inst := grantInsts[strings.TrimSpace(g.ResourceID)]
			if inst == nil {
				continue
			}
			if from != "" && from != strings.TrimSpace(inst.TenantID) {
				continue
			}
			add(g.ResourceID)
		case "domain":
			ad := grantDomains[strings.TrimSpace(g.ResourceID)]
			if ad == nil {
				continue
			}
			if from != "" && from != strings.TrimSpace(ad.TenantID) {
				continue
			}
			add(ad.InstanceID)
		}
	}
	// 本租拥有域名指向外租实例 → 配置页需能解析父实例 db_type
	owned, err := db.ListAccessDomainsInTenantContext(ctx, tid, "", "", "")
	if err != nil {
		return nil, err
	}
	var ownedInstIDs []string
	for _, ad := range owned {
		if iid := strings.TrimSpace(ad.InstanceID); iid != "" {
			ownedInstIDs = append(ownedInstIDs, iid)
		}
	}
	ownedInsts, err := db.GetInstancesByIDsContext(ctx, ownedInstIDs)
	if err != nil {
		return nil, err
	}
	for _, ad := range owned {
		iid := strings.TrimSpace(ad.InstanceID)
		inst := ownedInsts[iid]
		if inst == nil {
			continue
		}
		if strings.TrimSpace(inst.TenantID) == strings.TrimSpace(tid) {
			continue
		}
		add(iid)
	}
	// 与 viaAccess 展开结果再对齐一次（含 instance grant 展开出的库父实例）
	via, err := db.ListDatabasesViaInstanceAccessContext(ctx, tid, userID, "", "")
	if err != nil {
		return nil, err
	}
	for i := range via {
		add(via[i].InstanceID)
	}
	return out, nil
}

func writeListErr(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	if c.Request != nil && c.Request.Context().Err() != nil {
		return true
	}
	c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
	return true
}

func (h *InstanceHandler) VisibleTypes(c *gin.Context) {
	if middleware.ResourceOperator(c) {
		catalog, err := h.Store.ListTicketInstanceTypes()
		if err != nil {
			c.JSON(500, gin.H{"message": err.Error()})
			return
		}
		c.JSON(200, gin.H{"data": catalog, "catalog": catalog})
		return
	}
	allowed, catalog, err := h.Store.VisibleInstanceTypesForUser(middleware.UserID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if allowed == nil {
		allowed = []store.InstanceTypeOption{}
	}
	if catalog == nil {
		catalog = []store.InstanceTypeOption{}
	}
	c.JSON(http.StatusOK, gin.H{"data": allowed, "catalog": catalog})
}

// rejectUngrantedType 拦住实例管理里对未授权类型的写入。目录外的类型仍按原来的「其他」处理。
func (h *InstanceHandler) rejectUngrantedType(c *gin.Context, dbType string) bool {
	if middleware.ResourceOperator(c) {
		return false
	}
	dbType = strings.TrimSpace(dbType)
	if dbType == "" {
		return false
	}
	allowed, catalog, err := h.Store.VisibleInstanceTypesForUser(middleware.UserID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return true
	}
	inCatalog := false
	for _, t := range catalog {
		if strings.EqualFold(t.Value, dbType) {
			inCatalog = true
			break
		}
	}
	if !inCatalog {
		return false
	}
	for _, t := range allowed {
		if strings.EqualFold(t.Value, dbType) {
			return false
		}
	}
	c.JSON(http.StatusForbidden, gin.H{"message": "没有该实例类型的管理权限"})
	return true
}

func (h *InstanceHandler) List(c *gin.Context) {
	ctx := c.Request.Context()
	tid := middleware.TenantID(c)
	forceTenant := listScopeTenant(c)
	auditing := platformAdminAuditing(h.Store, c)
	var list []store.Instance
	var err error
	if auditing && !forceTenant {
		list, err = h.Store.ListInstancesPageContext(ctx, "", c.Query("db_type"), c.Query("q"))
	} else {
		list, err = h.Store.ListInstancesPageContext(ctx, tid, c.Query("db_type"), c.Query("q"))
		if err == nil {
			list, err = h.mergeHostedInstances(ctx, list, tid, c.Query("db_type"), c.Query("q"))
		}
	}
	if writeListErr(c, err) {
		return
	}
	if list == nil {
		list = []store.Instance{}
	}
	list = store.FilterVisibleInstancesByTenant(list, viewerForRequest(h.Store, c))
	if !auditing || forceTenant {
		list, err = h.mergeGrantedInstances(ctx, list, tid, middleware.UserID(c), c.Query("db_type"), c.Query("q"))
		if writeListErr(c, err) {
			return
		}
	}
	h.enrichInstanceTenants(list)
	for i := range list {
		redactInstance(&list[i])
	}
	c.JSON(http.StatusOK, gin.H{"data": list, "audit_scope": auditing && !forceTenant})
}

func (h *InstanceHandler) Get(c *gin.Context) {
	it, err := resolveInstanceInTenant(h.Store, c, c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "实例不存在"})
		return
	}
	viewer := viewerForRequest(h.Store, c)(it.TenantID)
	if !it.VisibleTo(viewer) {
		c.JSON(http.StatusForbidden, gin.H{"message": "无权访问该实例"})
		return
	}
	redactInstance(it)
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func isClickHouseInstance(dbType string) bool {
	return strings.EqualFold(strings.TrimSpace(dbType), "clickhouse")
}

// An omitted password keeps the stored value. Only an explicit ClickHouse
// request can remove it, and testing must never write that change.
func validatePasswordClear(dbType, password string) string {
	if !isClickHouseInstance(dbType) {
		return "仅 ClickHouse 支持清除密码"
	}
	if strings.TrimSpace(password) != "" {
		return "清除密码时不能同时填写新密码"
	}
	return ""
}

func (h *InstanceHandler) prepareInstanceCredentials(c *gin.Context, it, exist *store.Instance, clearPassword bool) bool {
	if isClickHouseInstance(it.DBType) {
		it.Username = dbprobe.ClickHouseUsername(it.Username)
	}
	if clearPassword {
		if msg := validatePasswordClear(it.DBType, it.Password); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return false
		}
		if exist == nil || !isClickHouseInstance(exist.DBType) {
			c.JSON(http.StatusBadRequest, gin.H{"message": "仅可清除已有 ClickHouse 实例的密码"})
			return false
		}
		it.Password = ""
	} else if exist != nil && strings.TrimSpace(it.Password) == "" {
		it.Password = exist.Password
	} else {
		enc, err := secret.Encrypt(h.Secret, it.Password)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "密码加密失败"})
			return false
		}
		it.Password = enc
	}
	if instanceNeedsPassword(it.DBType) && strings.TrimSpace(it.Password) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "该实例类型必须填写密码"})
		return false
	}
	return true
}

type testConnectionReq struct {
	ClickHouseProtocol string `json:"clickhouse_protocol"`
	ClearPassword      bool   `json:"clear_password"`
	ID                 string `json:"id"`
	DBType             string `json:"db_type"`
	Host               string `json:"host"`
	Port               int    `json:"port"`
	Username           string `json:"username"`
	Password           string `json:"password"`
}

func (h *InstanceHandler) TestConnection(c *gin.Context) {
	var req testConnectionReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "参数无效"})
		return
	}
	host := strings.TrimSpace(req.Host)
	dbType := strings.TrimSpace(req.DBType)
	user := strings.TrimSpace(req.Username)
	password := req.Password
	if isClickHouseInstance(dbType) {
		user = dbprobe.ClickHouseUsername(user)
	}
	if req.ClearPassword {
		if msg := validatePasswordClear(dbType, password); msg != "" {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": msg})
			return
		}
		password = ""
	}
	if host == "" {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "请填写连接主机"})
		return
	}
	if req.Port <= 0 {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "请填写端口"})
		return
	}
	if dbType == "" {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "请选择实例类型"})
		return
	}
	if instanceNeedsPassword(dbType) && user == "" {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "请填写账号"})
		return
	}
	var previous *store.Instance
	if !req.ClearPassword && strings.TrimSpace(password) == "" && strings.TrimSpace(req.ID) != "" {
		stored, err := h.loadInstance(c, strings.TrimSpace(req.ID))
		if err != nil || stored == nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": "实例不存在，无法使用已存密码"})
			return
		}
		previous = stored
		plain, err := secret.Decrypt(h.Secret, stored.Password)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": "解密已存密码失败：密钥可能已变更，请重新填写密码（请确认 app.crypto_secret 与入库时一致，或配置 crypto_secret_previous）"})
			return
		}
		password = plain
	}
	if instanceNeedsPassword(dbType) && strings.TrimSpace(password) == "" {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "请填写密码"})
		return
	}

	inst := &store.Instance{
		DBType:   dbType,
		Host:     host,
		Port:     req.Port,
		Username: user,
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
	defer cancel()

	var err error
	switch strings.ToLower(dbType) {
	case "host", "os", "主机":
		addr := net.JoinHostPort(host, strconv.Itoa(req.Port))
		var d net.Dialer
		conn, dialErr := d.DialContext(ctx, "tcp", addr)
		if dialErr != nil {
			err = dialErr
		} else {
			_ = conn.Close()
		}
	case "redis":
		err = redisquery.Ping(ctx, inst, redisquery.Options{Username: user, Password: password})
	case "kafka":
		err = kquery.Ping(ctx, inst)
	case "mongodb", "mongo", "elasticsearch", "es", "elastic", "cassandra":
		// 账号密码可选：未填则无认证探测，填了则带认证
		_, err = dbprobe.List(ctx, inst, password)
	case "clickhouse":
		if req.ClickHouseProtocol != "" {
			inst.Tags = []string{dbprobe.ClickHouseProtocolTag + "=" + req.ClickHouseProtocol}
		} else if previous != nil {
			inst.Tags = previous.Tags
		} else if req.ID == "" {
			inst.Tags = []string{dbprobe.ClickHouseProtocolTag + "=auto"}
		} else {
			stored, loadErr := h.loadInstance(c, req.ID)
			if loadErr != nil || stored == nil {
				c.JSON(http.StatusOK, gin.H{"ok": false, "message": "无法获取实例连接协议"})
				return
			}
			inst.Tags = stored.Tags
		}
		err = dbprobe.CheckClickHouseConnection(ctx, inst, password)
	case "mysql", "postgres", "postgresql", "tidb", "starrocks",
		"oceanbase", "cockroachdb", "cockroach", "sqlserver", "mssql", "oracle":
		if user == "" {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": "请填写账号"})
			return
		}
		_, err = dbprobe.List(ctx, inst, password)
	default:
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": "暂不支持该类型连接测试: " + dbType})
		return
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *InstanceHandler) Create(c *gin.Context) {
	var it store.Instance
	if err := c.ShouldBindJSON(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it.Name = strings.TrimSpace(it.Name)
	it.Host = strings.TrimSpace(it.Host)
	if it.Host == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "连接主机必填"})
		return
	}
	if store.IsHostInstanceType(it.DBType) {
		if len(it.Domains) == 0 && strings.TrimSpace(it.DomainName) == "" {
			it.Domains = []string{it.Host}
		}
		if strings.TrimSpace(it.Visibility) == "" {
			it.Visibility = "private"
		}
		if strings.TrimSpace(it.Username) == "" {
			it.Username = "sysadmin"
		}
	}
	if len(it.Domains) == 0 && strings.TrimSpace(it.DomainName) != "" {
		it.Domains = []string{strings.TrimSpace(it.DomainName)}
	}
	if it.Name == "" || len(it.Domains) == 0 || it.Port <= 0 || it.DBType == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "名称、域名、端口、类型必填"})
		return
	}
	if h.rejectUngrantedType(c, it.DBType) {
		return
	}
	if err := normalizeInstanceCloud(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := h.checkCloudAccountBind(c, &it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if msg := validateHostACL(&it); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	if isClickHouseInstance(it.DBType) {
		if err := dbprobe.PrepareClickHouseProtocol(&it, nil); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	if !h.prepareInstanceCredentials(c, &it, nil, false) {
		return
	}
	if err := applyInstanceLocation(h.Store, &it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it.TenantID = middleware.TenantID(c)
	if err := validateResourceACL(h.Store, it.TenantID, it.Visibility, it.AccessUsers, it.RoleIDs, it.Approvers); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if store.IsHostInstanceType(it.DBType) {
		cur, err := h.Store.FindHostByAddr(it.Host, "")
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		if cur != nil {
			if strings.TrimSpace(cur.TenantID) != strings.TrimSpace(it.TenantID) {
				c.JSON(http.StatusConflict, gin.H{"message": "连接主机 " + it.Host + " 已在其它租户登记为主机「" + cur.Name + "」"})
				return
			}
			before := *cur
			if fillHostBlanks(cur, &it) {
				if err := h.Store.UpdateInstance(cur); err != nil {
					c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
					return
				}
				_ = h.Store.AppendCmdbAudit(c.GetString(middleware.CtxUsername), "update", "instance", cur.ID, "api", redactInstanceCopy(before), redactInstanceCopy(*cur))
			}
			redactInstance(cur)
			c.JSON(http.StatusOK, gin.H{"data": cur, "message": "连接主机已登记为主机「" + cur.Name + "」，已补齐空项，未新建"})
			return
		}
	}
	if err := h.Store.CreateInstance(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "创建失败（可能是 host+port 已存在）: " + err.Error()})
		return
	}
	_, _ = h.Store.SyncAccessDomainsFromInstance(&it)
	_ = h.Store.AppendCmdbAudit(c.GetString(middleware.CtxUsername), "create", "instance", it.ID, "api", nil, redactInstanceCopy(it))
	redactInstance(&it)
	c.JSON(http.StatusOK, gin.H{"data": it})
}

// SyncHostsFromMonitor POST /instances/sync-hosts-from-monitor —
// 从「监控目标注册」全部 endpoints 提取主机，并按标签匹配区域、环境、标签。
// 已存在的主机：区域和环境只补空的；标签按键合并，缺的补上，监控里变了的更新，主机独有的保留。
// SSH 默认 sysadmin:22、私有可见（当前用户）。
func (h *InstanceHandler) SyncHostsFromMonitor(c *gin.Context) {
	if h.rejectUngrantedType(c, "host") {
		return
	}
	hosts, err := collectMonitorHosts(h.Store)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	envs, err := h.Store.ListEnvironments()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	regions, err := h.Store.ListRegions()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	binds, err := h.Store.ListRegionEnvBindings()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	tid := middleware.TenantID(c)
	who := actorName(c)
	if who == "" {
		who = "admin"
	}
	dedupe, err := mergeDuplicateHosts(h.Store, who)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	exist, err := h.Store.ListHostInstances()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	known := map[string]*store.Instance{}
	for i := range exist {
		if k := store.HostAddrKey(exist[i].Host); k != "" {
			known[k] = &exist[i]
		}
	}
	for i := range exist {
		for _, a := range nodecheck.HostAddrs(&exist[i]) {
			k := store.HostAddrKey(a)
			if _, ok := known[k]; !ok && k != "" {
				known[k] = &exist[i]
			}
		}
	}
	envByID := map[string]store.Environment{}
	for _, e := range envs {
		envByID[e.ID] = e
	}
	enc, err := secret.Encrypt(h.Secret, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "密码加密失败"})
		return
	}
	created, updated, skipped, unbound := 0, 0, 0, 0
	for _, mh := range hosts {
		regionID, envID, tags, envOK := matchMonitorHostLocation(mh.Labels, mh.Collectors, envs, regions, binds)
		envCode := ""
		if envOK {
			envCode = strings.TrimSpace(envByID[envID].Code)
		}
		if cur := known[store.HostAddrKey(mh.Host)]; cur != nil {
			if tid != "" && strings.TrimSpace(cur.TenantID) != tid {
				skipped++
				continue
			}
			fillRegion, fillEnv, fillCode := regionID, envID, envCode
			if id := strings.TrimSpace(cur.EnvID); id != "" {
				fillEnv = ""
				if e, ok := envByID[id]; ok {
					fillRegion = pickRegionForEnv(e, regions, binds)
					fillCode = strings.TrimSpace(e.Code)
				} else {
					fillRegion = ""
					fillCode = ""
				}
			}
			fillTags := monitorLabelsToTags(mh.Labels, fillCode)
			before := *cur
			changed := false
			if strings.TrimSpace(cur.RegionID) == "" && fillRegion != "" {
				cur.RegionID = fillRegion
				changed = true
			}
			if strings.TrimSpace(cur.EnvID) == "" && fillEnv != "" {
				cur.EnvID = fillEnv
				cur.IDC = fillCode
				changed = true
			}
			if next, tagChanged := mergeHostTagsFromMonitor(cur.Tags, fillTags, fillCode); tagChanged {
				cur.Tags = next
				changed = true
			}
			if !changed {
				skipped++
			} else if err := h.Store.UpdateInstance(cur); err != nil {
				*cur = before
				skipped++
			} else {
				_ = h.Store.AppendCmdbAudit(who, "update", "instance", cur.ID, "sync-hosts-from-monitor", redactInstanceCopy(before), redactInstanceCopy(*cur))
				updated++
			}
			if strings.TrimSpace(cur.EnvID) == "" {
				unbound++
			}
			continue
		}
		it := store.Instance{
			Name:        mh.Host,
			Host:        mh.Host,
			DomainName:  mh.Host,
			Domains:     []string{mh.Host},
			Port:        22,
			DBType:      "host",
			Username:    "sysadmin",
			Password:    enc,
			Visibility:  "private",
			AccessUsers: []string{who},
			Approvers:   []string{who},
			Description: "从监控目标自动同步",
			TenantID:    tid,
			RegionID:    regionID,
			EnvID:       envID,
			IDC:         envCode,
			Tags:        tags,
		}
		if err := h.Store.CreateInstance(&it); err != nil {
			skipped++
			continue
		}
		_, _ = h.Store.SyncAccessDomainsFromInstance(&it)
		_ = h.Store.AppendCmdbAudit(who, "create", "instance", it.ID, "sync-hosts-from-monitor", nil, redactInstanceCopy(it))
		saved := it
		known[store.HostAddrKey(mh.Host)] = &saved
		created++
		if strings.TrimSpace(it.EnvID) == "" {
			unbound++
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{
		"created": created,
		"updated": updated,
		"skipped": skipped,
		"unbound": unbound,
		"hosts":   len(hosts),
		"merged":  dedupe.Merged,
		"kept":    dedupe.Kept,
	}})
}

// monitorHost 一台从监控目标抽出的主机及其合并标签。
type monitorHost struct {
	Host       string
	Labels     map[string]string
	Collectors []string
}

func collectMonitorHosts(db *store.DB) ([]monitorHost, error) {
	jobs, err := db.ListMonitorJobs("")
	if err != nil {
		return nil, err
	}
	byHost := map[string]*monitorHost{}
	var order []string
	for _, j := range jobs {
		groups, err := db.ListMonitorTargetGroups(j.ID)
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			merged := mergeMonitorLabels(j.Labels, g.Labels)
			for _, ep := range splitMonitorEndpointList(g.Endpoints) {
				host := syncNormHost(hostFromMonitorEndpoint(ep))
				if host == "" {
					continue
				}
				cur := byHost[host]
				if cur == nil {
					cur = &monitorHost{Host: host, Labels: map[string]string{}}
					byHost[host] = cur
					order = append(order, host)
				}
				absorbMonitorLabels(cur, merged, j.Collector)
			}
		}
	}
	out := make([]monitorHost, 0, len(order))
	for _, host := range order {
		out = append(out, *byHost[host])
	}
	return out, nil
}

// mergeMonitorLabels 任务标签打底，组标签覆盖。
func mergeMonitorLabels(job, group map[string]string) map[string]string {
	out := map[string]string{}
	put := func(m map[string]string) {
		for k, v := range m {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k == "" || v == "" {
				continue
			}
			out[k] = v
		}
	}
	put(job)
	put(group)
	return out
}

// absorbMonitorLabels 把一组标签并进主机。已有非空值不替换。
func absorbMonitorLabels(dst *monitorHost, labels map[string]string, collector string) {
	if dst.Labels == nil {
		dst.Labels = map[string]string{}
	}
	for k, v := range labels {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		if strings.TrimSpace(dst.Labels[k]) == "" {
			dst.Labels[k] = v
		}
	}
	collector = strings.TrimSpace(collector)
	if collector == "" {
		return
	}
	for _, c := range dst.Collectors {
		if c == collector {
			return
		}
	}
	dst.Collectors = append(dst.Collectors, collector)
}

// matchMonitorHostLocation 用监控标签匹配环境与区域，并生成主机标签。
// 环境对不上目录时 region/env 为空，tags 仍保留原标签。
func matchMonitorHostLocation(labels map[string]string, collectors []string, envs []store.Environment, regions []store.Region, binds []store.RegionEnvBinding) (regionID, envID string, tags []string, envMatched bool) {
	env, ok := resolveMonitorEnv(labels, collectors, envs)
	code := ""
	if ok {
		envMatched = true
		envID = env.ID
		code = strings.TrimSpace(env.Code)
		regionID = pickRegionForEnv(env, regions, binds)
	}
	tags = monitorLabelsToTags(labels, code)
	return regionID, envID, tags, envMatched
}

func resolveMonitorEnv(labels map[string]string, collectors []string, envs []store.Environment) (store.Environment, bool) {
	var fromLabels []string
	for _, k := range []string{"idc", "env", "environment"} {
		if v := strings.TrimSpace(labels[k]); v != "" {
			fromLabels = append(fromLabels, v)
		}
	}
	if env, ok := lookupEnvironment(fromLabels, envs); ok {
		return env, true
	}
	return lookupEnvironment(collectors, envs)
}

func lookupEnvironment(candidates []string, envs []store.Environment) (store.Environment, bool) {
	byCode := map[string]store.Environment{}
	byName := map[string]store.Environment{}
	for _, e := range envs {
		if c := strings.ToLower(strings.TrimSpace(e.Code)); c != "" {
			byCode[c] = e
		}
		if n := strings.ToLower(strings.TrimSpace(e.Name)); n != "" {
			byName[n] = e
		}
	}
	for _, raw := range candidates {
		key := strings.ToLower(strings.TrimSpace(raw))
		if key == "" {
			continue
		}
		if e, ok := byCode[key]; ok {
			return e, true
		}
		if e, ok := byName[key]; ok {
			return e, true
		}
	}
	return store.Environment{}, false
}

func pickRegionForEnv(env store.Environment, regions []store.Region, binds []store.RegionEnvBinding) string {
	seen := map[string]bool{}
	var ids []string
	for _, b := range binds {
		if b.EnvID != env.ID || strings.TrimSpace(b.RegionID) == "" || seen[b.RegionID] {
			continue
		}
		seen[b.RegionID] = true
		ids = append(ids, b.RegionID)
	}
	if len(ids) == 0 {
		return ""
	}
	if len(ids) == 1 {
		return ids[0]
	}
	byID := map[string]store.Region{}
	for _, r := range regions {
		byID[r.ID] = r
	}
	want := map[string]bool{}
	for _, s := range []string{env.Code, env.Name} {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" {
			want[s] = true
		}
	}
	var hit []string
	for _, id := range ids {
		r := byID[id]
		if want[strings.ToLower(strings.TrimSpace(r.Code))] || want[strings.ToLower(strings.TrimSpace(r.Name))] {
			hit = append(hit, id)
		}
	}
	if len(hit) == 1 {
		return hit[0]
	}
	return ""
}

// mergeHostTagsFromMonitor 按键把监控标签并进主机标签。
// 主机没有的键补上，两边都有且值不同时用监控的值，只在主机上的键保留。
// envCode 非空时 idc= 固定为该环境编码，不跟监控里的 idc 走。
func mergeHostTagsFromMonitor(existing, fromMonitor []string, envCode string) (next []string, changed bool) {
	type monTag struct{ key, val string }
	mon := map[string]monTag{}
	var monKeys []string
	for _, raw := range fromMonitor {
		k, v, ok := splitInstanceTagKV(raw)
		if !ok {
			continue
		}
		lk := strings.ToLower(k)
		if _, seen := mon[lk]; seen {
			continue
		}
		mon[lk] = monTag{key: k, val: v}
		monKeys = append(monKeys, lk)
	}
	seen := map[string]bool{}
	for _, raw := range existing {
		raw = strings.TrimSpace(raw)
		k, v, ok := splitInstanceTagKV(raw)
		if !ok {
			if raw != "" {
				next = append(next, raw)
			}
			continue
		}
		lk := strings.ToLower(k)
		if seen[lk] {
			changed = true
			continue
		}
		seen[lk] = true
		if mv, ok := mon[lk]; ok && mv.val != v {
			next = append(next, k+"="+mv.val)
			changed = true
			continue
		}
		next = append(next, raw)
	}
	for _, lk := range monKeys {
		if seen[lk] {
			continue
		}
		seen[lk] = true
		mv := mon[lk]
		next = append(next, mv.key+"="+mv.val)
		changed = true
	}
	if strings.TrimSpace(envCode) == "" {
		return next, changed
	}
	it := store.Instance{DBType: "host", Tags: next}
	syncInstanceMonitorTags(&it, envCode)
	if !hostTagsEqual(next, it.Tags) {
		changed = true
	}
	return it.Tags, changed
}

func hostTagsEqual(a, b []string) bool {
	ma, mb := hostTagMap(a), hostTagMap(b)
	if len(ma) != len(mb) {
		return false
	}
	for k, v := range ma {
		if mb[k] != v {
			return false
		}
	}
	return true
}

func hostTagMap(tags []string) map[string]string {
	out := map[string]string{}
	for _, raw := range tags {
		k, v, ok := splitInstanceTagKV(raw)
		if !ok {
			continue
		}
		out[strings.ToLower(k)] = v
	}
	return out
}

func monitorLabelsToTags(labels map[string]string, envCode string) []string {
	keys := make([]string, 0, len(labels))
	clean := map[string]string{}
	for k, v := range labels {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		if _, ok := clean[k]; ok {
			continue
		}
		clean[k] = v
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tags := make([]string, 0, len(keys))
	for _, k := range keys {
		tags = append(tags, k+"="+clean[k])
	}
	if strings.TrimSpace(envCode) == "" {
		return tags
	}
	it := store.Instance{DBType: "host", Tags: tags}
	syncInstanceMonitorTags(&it, envCode)
	return it.Tags
}

func splitMonitorEndpointList(s string) []string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '\n' || r == ';' || r == ' ' || r == '\t'
	})
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func hostFromMonitorEndpoint(ep string) string {
	ep = strings.TrimSpace(ep)
	ep = strings.TrimPrefix(ep, "http://")
	ep = strings.TrimPrefix(ep, "https://")
	if i := strings.IndexByte(ep, '/'); i >= 0 {
		ep = ep[:i]
	}
	if ep == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(ep); err == nil {
		return h
	}
	// IPv4 host:port（无括号）
	if i := strings.LastIndexByte(ep, ':'); i > 0 {
		if _, err := strconv.Atoi(ep[i+1:]); err == nil {
			return ep[:i]
		}
	}
	return ep
}

func syncNormHost(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return strings.TrimSuffix(s, ".")
}

func (h *InstanceHandler) Update(c *gin.Context) {
	exist, err := h.Store.GetInstanceInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || exist == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "实例不存在"})
		return
	}
	var req struct {
		store.Instance
		ClearPassword bool `json:"clear_password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it := req.Instance
	it.ID = exist.ID
	it.TenantID = exist.TenantID
	if h.rejectUngrantedType(c, exist.DBType) || h.rejectUngrantedType(c, it.DBType) {
		return
	}
	it.Host = strings.TrimSpace(it.Host)
	if it.Host == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "连接主机必填"})
		return
	}
	if isClickHouseInstance(it.DBType) {
		if err := dbprobe.PrepareClickHouseProtocol(&it, exist); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	if !h.prepareInstanceCredentials(c, &it, exist, req.ClearPassword) {
		return
	}
	if store.IsHostInstanceType(it.DBType) {
		if len(it.Domains) == 0 && strings.TrimSpace(it.DomainName) == "" {
			it.Domains = []string{it.Host}
		}
		if strings.TrimSpace(it.Visibility) == "" {
			it.Visibility = "private"
		}
	}
	if msg := validateHostACL(&it); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	if store.IsHostInstanceType(it.DBType) && store.HostAddrKey(it.Host) != store.HostAddrKey(exist.Host) {
		other, err := h.Store.FindHostByAddr(it.Host, exist.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		if other != nil {
			c.JSON(http.StatusConflict, gin.H{"message": "连接主机 " + it.Host + " 已登记为主机「" + other.Name + "」，不能改成同一地址"})
			return
		}
	}
	if err := validateResourceACL(h.Store, it.TenantID, it.Visibility, it.AccessUsers, it.RoleIDs, it.Approvers); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := normalizeInstanceCloud(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := h.checkCloudAccountBind(c, &it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := applyInstanceLocation(h.Store, &it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := h.Store.UpdateInstance(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	_, _ = h.Store.SyncAccessDomainsFromInstance(&it)
	_ = h.Store.AppendCmdbAudit(c.GetString(middleware.CtxUsername), "update", "instance", it.ID, "api", redactInstanceCopy(*exist), redactInstanceCopy(it))
	redactInstance(&it)
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func validateHostACL(it *store.Instance) string {
	if it == nil || !store.IsHostInstanceType(it.DBType) {
		return ""
	}
	vis := strings.ToLower(strings.TrimSpace(it.Visibility))
	if vis == "" {
		vis = "private"
		it.Visibility = "private"
	}
	if vis != "private" {
		return ""
	}
	if len(it.AccessUsers) == 0 && len(it.RoleIDs) == 0 {
		return "主机私有可见时须指定可访问用户或绑定角色"
	}
	return ""
}

func (h *InstanceHandler) Delete(c *gin.Context) {
	id := c.Param("id")
	exist, _ := h.loadInstance(c, id)
	if exist == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "实例不存在"})
		return
	}
	if strings.EqualFold(strings.TrimSpace(exist.DBType), "host") {
		refs, err := collectHostRefs(h.Store, exist)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "检查主机引用失败: " + err.Error()})
			return
		}
		if len(refs) > 0 {
			c.JSON(http.StatusConflict, gin.H{
				"message": "主机「" + exist.Name + "」仍被使用，请先下线节点并删除 Agent：" + formatHostRefs(refs),
				"data":    refs,
			})
			return
		}
	}
	var delErr error
	if platformAdminAuditing(h.Store, c) {
		delErr = h.Store.DeleteInstance(id)
	} else {
		delErr = h.Store.DeleteInstanceInTenant(id, middleware.TenantID(c))
	}
	if delErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": delErr.Error()})
		return
	}
	var before any
	if exist != nil {
		before = redactInstanceCopy(*exist)
	}
	_ = h.Store.AppendCmdbAudit(c.GetString(middleware.CtxUsername), "delete", "instance", id, "api", before, nil)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// AssignTenant POST /instances/:id/assign-tenant — 平台审计会话下将实例划拨到目标租户。
func (h *InstanceHandler) AssignTenant(c *gin.Context) {
	if !platformAdminAuditing(h.Store, c) {
		c.JSON(http.StatusForbidden, gin.H{"message": "仅平台管理员可在平台模式下划拨资源"})
		return
	}
	var req struct {
		TenantID string `json:"tenant_id"`
	}
	_ = c.ShouldBindJSON(&req)
	to := strings.TrimSpace(req.TenantID)
	if to == "" {
		to = middleware.TenantID(c)
	}
	if to == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "目标租户必填"})
		return
	}
	id := c.Param("id")
	if err := h.Store.AssignInstanceTenant(id, to); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	_ = h.Store.AppendTenantAudit(to, middleware.UserID(c), "resource.assign", "instance:"+id)
	it, _ := h.Store.GetInstance(id)
	if it != nil {
		h.enrichInstanceTenants([]store.Instance{*it})
		redactInstance(it)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": it})
}

func (h *InstanceHandler) kafkaInstance(c *gin.Context) (*store.Instance, bool) {
	inst, err := h.loadInstance(c, c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return nil, false
	}
	if inst == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "实例不存在"})
		return nil, false
	}
	if strings.ToLower(strings.TrimSpace(inst.DBType)) != "kafka" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "实例不是 Kafka"})
		return nil, false
	}
	return inst, true
}

func (h *InstanceHandler) ListKafkaTopics(c *gin.Context) {
	inst, ok := h.kafkaInstance(c)
	if !ok {
		return
	}
	lite := c.Query("lite") == "1" || strings.EqualFold(c.Query("lite"), "true")
	refresh := c.Query("refresh") == "1" || strings.EqualFold(c.Query("refresh"), "true")
	timeout := 60 * time.Second
	if lite {
		timeout = 8 * time.Second
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()
	list, err := kquery.ListTopicDetails(ctx, inst, lite, refresh)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []kquery.TopicDetail{}
	}
	c.JSON(http.StatusOK, gin.H{"data": list, "lite": lite})
}

func (h *InstanceHandler) KafkaTopicStats(c *gin.Context) {
	inst, ok := h.kafkaInstance(c)
	if !ok {
		return
	}
	var body struct {
		Names []string `json:"names"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "names 必填"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	list, err := kquery.TopicPageStats(ctx, inst, body.Names)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []kquery.TopicDetail{}
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func (h *InstanceHandler) DeleteKafkaTopic(c *gin.Context) {
	c.JSON(http.StatusForbidden, gin.H{"message": "删除 Topic 请提交 Kafka 工单审批"})
}

func (h *InstanceHandler) GetKafkaTopicPartitions(c *gin.Context) {
	inst, ok := h.kafkaInstance(c)
	if !ok {
		return
	}
	topic := strings.TrimSpace(c.Param("topic"))
	if topic == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "topic 必填"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	list, err := kquery.DescribePartitions(ctx, inst, topic)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []kquery.PartitionDetail{}
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func (h *InstanceHandler) GetKafkaTopicConfigs(c *gin.Context) {
	inst, ok := h.kafkaInstance(c)
	if !ok {
		return
	}
	topic := strings.TrimSpace(c.Param("topic"))
	if topic == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "topic 必填"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	list, err := kquery.DescribeTopicConfigs(ctx, inst, topic)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []kquery.TopicConfigEntry{}
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func (h *InstanceHandler) GetKafkaTopicLogs(c *gin.Context) {
	inst, ok := h.kafkaInstance(c)
	if !ok {
		return
	}
	topic := strings.TrimSpace(c.Param("topic"))
	if topic == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "topic 必填"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	list, err := kquery.DescribeTopicLogs(ctx, inst, topic)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []kquery.TopicLogEntry{}
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func (h *InstanceHandler) QueryKafkaTopicMessages(c *gin.Context) {
	inst, ok := h.kafkaInstance(c)
	if !ok {
		return
	}
	topic := strings.TrimSpace(c.Param("topic"))
	if topic == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "topic 必填"})
		return
	}
	partition := -1
	if p := c.Query("partition"); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n >= 0 {
			partition = n
		}
	}
	limit := 50
	if l := c.Query("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	offset := int64(-1)
	if o := c.Query("offset"); o != "" {
		if n, err := strconv.ParseInt(o, 10, 64); err == nil && n >= 0 {
			offset = n
		}
	}
	sortOrder := "oldest"
	if c.Query("sort") == "newest" {
		sortOrder = "newest"
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	list, err := kquery.ReadMessages(ctx, inst, topic, partition, limit, offset, sortOrder, time.Time{})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []kquery.KafkaMessage{}
	}
	if middleware.IsPATAuth(c) {
		cols := configuredMaskColumns(h.Store)
		if colmask.TopicCarriesSensitiveName(topic, cols) {
			for i := range list {
				list[i].Value = ""
			}
		} else {
			for i := range list {
				list[i].Value = colmask.MaskJSONText(list[i].Value, cols)
				list[i].Key = colmask.MaskJSONText(list[i].Key, cols)
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func (h *InstanceHandler) redisInstance(c *gin.Context) (*store.Instance, string, bool) {
	inst, err := h.loadInstance(c, c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return nil, "", false
	}
	if inst == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "实例不存在"})
		return nil, "", false
	}
	if strings.ToLower(strings.TrimSpace(inst.DBType)) != "redis" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "实例不是 Redis"})
		return nil, "", false
	}
	password := ""
	if strings.TrimSpace(inst.Password) != "" {
		plain, decErr := secret.Decrypt(h.Secret, inst.Password)
		if decErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "解密实例密码失败: " + decErr.Error()})
			return nil, "", false
		}
		password = plain
	}
	return inst, password, true
}

func (h *InstanceHandler) ListRedisDatabases(c *gin.Context) {
	inst, password, ok := h.redisInstance(c)
	if !ok {
		return
	}
	domain := strings.TrimSpace(c.Query("domain"))
	if domain != "" {
		if err := ensureTicketDomainVisible(h.Store, c, inst, domain); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	host, err := redisquery.ResolveHost(inst, domain)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	list, err := redisquery.ListDatabasesWithKeys(ctx, inst, redisquery.Options{Username: inst.Username, Password: password, Host: host})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func (h *InstanceHandler) ExecuteRedis(c *gin.Context) {
	inst, password, ok := h.redisInstance(c)
	if !ok {
		return
	}
	var req struct {
		Command    string `json:"command"`
		SQLContent string `json:"sql_content"`
		DBName     string `json:"db_name"`
		Domain     string `json:"domain"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	domain := strings.TrimSpace(req.Domain)
	if domain != "" {
		if err := ensureTicketDomainVisible(h.Store, c, inst, domain); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	host, err := redisquery.ResolveHost(inst, domain)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	cmd := strings.TrimSpace(req.Command)
	if cmd == "" {
		cmd = strings.TrimSpace(req.SQLContent)
	}
	if middleware.IsPATAuth(c) {
		rejectPAT := func(msg string) {
			it := &store.QueryAudit{
				Kind: "redis", Target: strings.TrimSpace(req.DBName), Statement: cmd,
				Success: false, Message: msg,
			}
			fillInstanceAudit(it, inst)
			recordQueryAudit(h.Store, c, it)
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		}
		if name, denied := redisquery.PATDangerDenied(cmd); denied {
			rejectPAT(fmt.Sprintf("PAT 不允许执行危险命令: %s", name))
			return
		}
		if redisquery.PATExportDenied(cmd) {
			rejectPAT("PAT 不允许执行 COPY、DUMP、MIGRATE、RESTORE 或 BGSAVE")
			return
		}
		if redisquery.PATFullScanDenied(cmd) {
			rejectPAT("PAT 不允许执行没有具体前缀的 SCAN")
			return
		}
	}
	dbName := strings.TrimSpace(req.DBName)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	res, err := redisquery.Execute(ctx, inst, redisquery.Options{Username: inst.Username, Password: password, Host: host}, dbName, cmd)
	if err != nil {
		it := &store.QueryAudit{
			Kind: "redis", Target: dbName, Statement: cmd,
			Success: false, Message: err.Error(),
		}
		fillInstanceAudit(it, inst)
		if respondInteractiveQueryErr(c, err) {
			it.Message = "查询已终止"
			recordQueryAudit(h.Store, c, it)
			return
		}
		recordQueryAudit(h.Store, c, it)
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it := &store.QueryAudit{
		Kind: "redis", Target: dbName, Statement: cmd,
		Success: true,
	}
	if res != nil {
		it.RowCount = res.RowCount
		it.ElapsedMS = res.TimeMs
	}
	fillInstanceAudit(it, inst)
	recordQueryAudit(h.Store, c, it)
	if middleware.IsPATAuth(c) && res != nil {
		cols := configuredMaskColumns(h.Store)
		colmask.MaskTabular(res.Columns, res.Rows, cols)
		res.Raw = colmask.MaskJSONText(res.Raw, cols)
	}
	c.JSON(http.StatusOK, res)
}

type DatabaseHandler struct {
	Store  *store.DB
	Secret string
}

type liveDBItem struct {
	Name       string `json:"name"`
	System     bool   `json:"system"`
	Registered bool   `json:"registered"`
}

func (h *DatabaseHandler) ListLive(c *gin.Context) {
	inst, err := resolveInstanceInTenant(h.Store, c, c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if inst == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "实例不存在"})
		return
	}
	registered, err := h.liveRegisteredDatabases(c, inst)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	password, err := secret.Decrypt(h.Secret, inst.Password)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"data": mergeLive(nil, registered), "live": false, "message": "实例密码解密失败"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	live, err := dbprobe.List(ctx, inst, password)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"data": mergeLive(nil, registered), "live": false, "message": "无法连接实例拉取库列表，可手动输入库名: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": mergeLive(live, registered), "live": true})
}

// liveRegisteredDatabases 默认只返回本租已登记库。
// include_granted=1 时并入库授权和域名/实例授权展开的库；仅因域名授权可见时，再并上全部被授库名。
// 其它页面不带这个参数，实连结果与原来一致。
func (h *DatabaseHandler) liveRegisteredDatabases(c *gin.Context, inst *store.Instance) ([]store.Database, error) {
	if platformAdminAuditing(h.Store, c) {
		return h.Store.ListDatabases(inst.ID, "")
	}
	tid := effectiveListTenantID(h.Store, c)
	list, err := h.Store.ListDatabasesInTenant(tid, inst.ID, "")
	if err != nil || !includeGrantedDatabases(c) {
		return list, err
	}
	uid := middleware.UserID(c)
	extra, err := h.Store.ListGrantedDatabases(tid, uid, inst.ID, "")
	if err != nil {
		return nil, err
	}
	list = appendDatabasesByID(list, extra)
	// 本租实例只补登记在该实例上的授权库。域名展开会把同实例上其它租户的库带进来，不用于本租实连。
	if strings.TrimSpace(inst.TenantID) == tid {
		return list, nil
	}
	via, err := h.Store.ListDatabasesViaInstanceAccess(tid, uid, inst.ID, "")
	if err != nil {
		return nil, err
	}
	list = appendDatabasesByID(list, via)
	only, err := cdcDomainGrantOnly(h.Store, tid, uid, inst)
	if err != nil {
		return nil, err
	}
	if !only {
		return list, nil
	}
	all, err := h.Store.ListGrantedDatabases(tid, uid, "", "")
	if err != nil {
		return nil, err
	}
	return appendDatabasesByID(list, all), nil
}

func includeGrantedDatabases(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v := strings.TrimSpace(c.Query("include_granted"))
	return v == "1" || strings.EqualFold(v, "true")
}

func appendDatabasesByID(list []store.Database, extra []store.Database) []store.Database {
	seen := map[string]struct{}{}
	for i := range list {
		if id := strings.TrimSpace(list[i].ID); id != "" {
			seen[id] = struct{}{}
		}
	}
	for _, it := range extra {
		id := strings.TrimSpace(it.ID)
		if id != "" {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
		}
		list = append(list, it)
	}
	return list
}

func mergeLive(live []dbprobe.Item, registered []store.Database) []liveDBItem {
	regSet := map[string]struct{}{}
	for _, r := range registered {
		regSet[r.DBName] = struct{}{}
	}
	seen := map[string]struct{}{}
	out := make([]liveDBItem, 0, len(live)+len(registered))
	for _, it := range live {
		seen[it.Name] = struct{}{}
		_, registered := regSet[it.Name]
		out = append(out, liveDBItem{Name: it.Name, System: it.System, Registered: registered})
	}
	for _, r := range registered {
		if _, ok := seen[r.DBName]; ok {
			continue
		}
		out = append(out, liveDBItem{Name: r.DBName, System: dbprobe.IsSystem(r.DBName), Registered: true})
	}
	return out
}

func (h *DatabaseHandler) enrichDatabaseTenants(ctx context.Context, list []store.Database) {
	if ctx == nil {
		ctx = context.Background()
	}
	names := map[string]string{}
	if ts, err := h.Store.ListTenantsContext(ctx); err == nil {
		for _, t := range ts {
			names[t.ID] = t.Name
			if t.Name == "" {
				names[t.ID] = t.Code
			}
		}
	}
	instIDs := make([]string, 0, len(list))
	for i := range list {
		if id := strings.TrimSpace(list[i].InstanceID); id != "" {
			instIDs = append(instIDs, id)
		}
	}
	briefs, _ := h.Store.ListInstanceLabelsContext(ctx, instIDs)
	ids := make([]string, 0, len(list))
	for i := range list {
		if id := strings.TrimSpace(list[i].ID); id != "" {
			ids = append(ids, id)
		}
	}
	raws, rawErr := h.Store.LookupDatabaseTenantIDsContext(ctx, ids)
	if rawErr != nil {
		raws = nil
	}
	for i := range list {
		iid := strings.TrimSpace(list[i].InstanceID)
		brief := briefs[iid]
		instTenant := ""
		if brief.ID != "" {
			list[i].InstanceName = brief.Name
			instTenant = brief.TenantID
		}
		raw := ""
		if raws != nil {
			raw = raws[list[i].ID]
		}
		list[i].TenantID = store.ResolveListedDatabaseTenant(raw, rawErr == nil, instTenant, list[i].TenantID, "")
		if n := names[list[i].TenantID]; n != "" {
			list[i].TenantName = n
		}
	}
}

func (h *DatabaseHandler) List(c *gin.Context) {
	ctx := c.Request.Context()
	tid := middleware.TenantID(c)
	forceTenant := listScopeTenant(c)
	auditing := platformAdminAuditing(h.Store, c)
	var list []store.Database
	var err error
	if auditing && !forceTenant {
		list, err = h.Store.ListDatabasesContext(ctx, c.Query("instance_id"), c.Query("q"))
	} else {
		list, err = h.Store.ListDatabasesInTenantContext(ctx, tid, c.Query("instance_id"), c.Query("q"))
	}
	if writeListErr(c, err) {
		return
	}
	list = store.FilterVisibleDatabasesByTenant(list, viewerForRequest(h.Store, c))
	if !auditing || forceTenant {
		instQ := c.Query("instance_id")
		q := c.Query("q")
		uid := middleware.UserID(c)
		extra, gerr := h.Store.ListGrantedDatabasesContext(ctx, tid, uid, instQ, q)
		if writeListErr(c, gerr) {
			return
		}
		viaAccess, aerr := h.Store.ListDatabasesViaInstanceAccessContext(ctx, tid, uid, instQ, q)
		if writeListErr(c, aerr) {
			return
		}
		seen := map[string]struct{}{}
		for i := range list {
			seen[list[i].ID] = struct{}{}
		}
		for _, it := range extra {
			if _, ok := seen[it.ID]; ok {
				continue
			}
			seen[it.ID] = struct{}{}
			list = append(list, it)
		}
		for _, it := range viaAccess {
			if _, ok := seen[it.ID]; ok {
				continue
			}
			seen[it.ID] = struct{}{}
			list = append(list, it)
		}
	}
	h.enrichDatabaseTenants(c.Request.Context(), list)
	c.JSON(http.StatusOK, gin.H{"data": list, "audit_scope": auditing && !forceTenant})
}

// AssignTenant POST /databases/:id/assign-tenant — 只改库归属，实例地址可留在原租户。
func (h *DatabaseHandler) AssignTenant(c *gin.Context) {
	to, ok := parseAssignTenantID(h.Store, c)
	if !ok {
		return
	}
	id := c.Param("id")
	if err := h.Store.AssignDatabaseTenant(id, to); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	_ = h.Store.AppendTenantAudit(to, middleware.UserID(c), "resource.assign", "database:"+id)
	it, _ := h.Store.GetDatabase(id)
	if it != nil {
		list := []store.Database{*it}
		h.enrichDatabaseTenants(c.Request.Context(), list)
		it = &list[0]
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": it})
}

// AssignTenantBatch POST /databases/assign-tenant — 批量指定库归属租户。
func (h *DatabaseHandler) AssignTenantBatch(c *gin.Context) {
	if !platformAdminAuditing(h.Store, c) {
		c.JSON(http.StatusForbidden, gin.H{"message": "仅平台管理员可在平台模式下划拨资源"})
		return
	}
	var req struct {
		TenantID string   `json:"tenant_id"`
		IDs      []string `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	to := strings.TrimSpace(req.TenantID)
	if to == "" {
		to = middleware.TenantID(c)
	}
	if to == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "目标租户必填"})
		return
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(req.IDs))
	for _, id := range req.IDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "ids 必填"})
		return
	}
	type failItem struct {
		ID      string `json:"id"`
		DBName  string `json:"db_name,omitempty"`
		Message string `json:"message"`
	}
	okCount := 0
	failed := make([]failItem, 0)
	actor := middleware.UserID(c)
	for _, id := range ids {
		dbName := ""
		if it, _ := h.Store.GetDatabase(id); it != nil {
			dbName = it.DBName
		}
		if err := h.Store.AssignDatabaseTenant(id, to); err != nil {
			failed = append(failed, failItem{ID: id, DBName: dbName, Message: err.Error()})
			continue
		}
		okCount++
		_ = h.Store.AppendTenantAudit(to, actor, "resource.assign", "database:"+id)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok_count":   okCount,
		"fail_count": len(failed),
		"failed":     failed,
	})
}

func (h *DatabaseHandler) Create(c *gin.Context) {
	var it store.Database
	if err := c.ShouldBindJSON(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if it.InstanceID == "" || it.DBName == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "instance_id 与 db_name 必填"})
		return
	}
	if it.QueryTimeoutSec < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "读查询超时不能为负数"})
		return
	}
	inst, err := resolveInstanceInTenant(h.Store, c, it.InstanceID)
	if err != nil || inst == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "实例未登记，请先在配置中创建实例"})
		return
	}
	bound, err := store.ValidateDatabaseDomains(inst, it.Domains)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it.Domains = bound
	it.TenantID = middleware.TenantID(c)
	if it.TenantID == "" {
		it.TenantID = inst.TenantID
	}
	if err := validateResourceACL(h.Store, it.TenantID, it.Visibility, it.AccessUsers, it.RoleIDs, it.Approvers); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := h.Store.CreateDatabase(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "创建失败（库名可能已存在）: " + err.Error()})
		return
	}
	_ = h.Store.AppendCmdbAudit(c.GetString(middleware.CtxUsername), "create", "database", it.ID, "api", nil, it)
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *DatabaseHandler) CreateBatch(c *gin.Context) {
	var req struct {
		InstanceID      string   `json:"instance_id"`
		DBNames         []string `json:"db_names"`
		Approvers       []string `json:"approvers"`
		Visibility      string   `json:"visibility"`
		AccessUsers     []string `json:"access_users"`
		RoleIDs         []string `json:"role_ids"`
		Tags            []string `json:"tags"`
		Domains         []string `json:"domains"`
		QueryTimeoutSec int      `json:"query_timeout_sec"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if strings.TrimSpace(req.InstanceID) == "" || len(req.DBNames) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "instance_id 与 db_names 必填"})
		return
	}
	if req.QueryTimeoutSec < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "读查询超时不能为负数"})
		return
	}
	inst, err := resolveInstanceInTenant(h.Store, c, req.InstanceID)
	if err != nil || inst == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "实例未登记，请先在配置中创建实例"})
		return
	}
	bound, err := store.ValidateDatabaseDomains(inst, req.Domains)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	tid := middleware.TenantID(c)
	if tid == "" {
		tid = inst.TenantID
	}
	if err := validateResourceACL(h.Store, tid, req.Visibility, req.AccessUsers, req.RoleIDs, req.Approvers); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	created, skipped, err := h.Store.CreateDatabases(&store.Database{
		TenantID:        tid,
		InstanceID:      req.InstanceID,
		Approvers:       req.Approvers,
		Visibility:      req.Visibility,
		AccessUsers:     req.AccessUsers,
		RoleIDs:         req.RoleIDs,
		Tags:            req.Tags,
		Domains:         bound,
		QueryTimeoutSec: req.QueryTimeoutSec,
	}, req.DBNames)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "创建失败: " + err.Error()})
		return
	}
	if len(created) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "所选库均已登记"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"created": created, "skipped": skipped}})
}

func (h *DatabaseHandler) Update(c *gin.Context) {
	var exist *store.Database
	var err error
	if platformAdminAuditing(h.Store, c) {
		exist, err = h.Store.GetDatabase(c.Param("id"))
	} else {
		exist, err = h.Store.GetDatabaseInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	}
	if err != nil || exist == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "库未登记"})
		return
	}
	var it store.Database
	if err := c.ShouldBindJSON(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it.ID = exist.ID
	it.InstanceID = exist.InstanceID
	if it.DBName == "" {
		it.DBName = exist.DBName
	}
	if it.QueryTimeoutSec < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "读查询超时不能为负数"})
		return
	}
	inst, err := resolveParentInstance(h.Store, c, exist)
	if err != nil || inst == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "实例未登记，请先在配置中创建实例"})
		return
	}
	it.Domains, it.Tags = store.AlignDatabaseDomainBinding(exist.Tags, it.Tags, it.Domains)
	bound, err := store.ValidateDatabaseDomains(inst, it.Domains)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it.Domains = bound
	aclTid := h.Store.EffectiveDatabaseTenantID(exist.ID, exist.InstanceID, exist.TenantID, middleware.TenantID(c))
	merged, dropped, err := mergeDatabaseApprovers(h.Store, aclTid, exist.Approvers, it.Approvers)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it.Approvers = merged
	if err := validateResourceACL(h.Store, aclTid, it.Visibility, it.AccessUsers, it.RoleIDs, it.Approvers); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := h.Store.UpdateDatabase(&it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	_ = h.Store.AppendCmdbAudit(c.GetString(middleware.CtxUsername), "update", "database", it.ID, "api", exist, it)
	c.JSON(http.StatusOK, gin.H{"data": it, "dropped_approvers": dropped})
}

type batchDBACLReq struct {
	IDs         []string `json:"ids"`
	Approvers   []string `json:"approvers"`
	AccessUsers []string `json:"access_users"`
}

type batchDBFail struct {
	ID      string `json:"id"`
	DBName  string `json:"db_name,omitempty"`
	Message string `json:"message"`
}

// loadBatchDatabases 加载勾选库并确认同属一个租户，返回库列表与该租户 ID。
func (h *DatabaseHandler) loadBatchDatabases(c *gin.Context, rawIDs []string) ([]store.Database, string, bool) {
	ids := uniqueTrimmedNames(rawIDs)
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先勾选库"})
		return nil, "", false
	}
	auditing := platformAdminAuditing(h.Store, c)
	scope := effectiveListTenantID(h.Store, c)
	out := make([]store.Database, 0, len(ids))
	tenant := ""
	for _, id := range ids {
		var it *store.Database
		var err error
		if auditing {
			it, err = h.Store.GetDatabase(id)
		} else {
			it, err = h.Store.GetDatabaseInTenant(id, scope)
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return nil, "", false
		}
		if it == nil {
			c.JSON(http.StatusNotFound, gin.H{"message": "库未登记或无权限: " + id})
			return nil, "", false
		}
		tid := h.Store.EffectiveDatabaseTenantID(it.ID, it.InstanceID, it.TenantID, middleware.TenantID(c))
		it.TenantID = tid
		if tenant == "" {
			tenant = tid
		} else if tid != tenant {
			c.JSON(http.StatusBadRequest, gin.H{"message": "请选择同一租户下的库"})
			return nil, "", false
		}
		out = append(out, *it)
	}
	return out, tenant, true
}

func (h *DatabaseHandler) saveBatch(c *gin.Context, list []store.Database, apply func(it *store.Database) string) {
	okCount := 0
	failed := make([]batchDBFail, 0)
	user := c.GetString(middleware.CtxUsername)
	for i := range list {
		before := list[i]
		it := list[i]
		if msg := apply(&it); msg != "" {
			failed = append(failed, batchDBFail{ID: it.ID, DBName: it.DBName, Message: msg})
			continue
		}
		if err := h.Store.UpdateDatabase(&it); err != nil {
			failed = append(failed, batchDBFail{ID: it.ID, DBName: it.DBName, Message: err.Error()})
			continue
		}
		okCount++
		_ = h.Store.AppendCmdbAudit(user, "update", "database", it.ID, "api", before, it)
	}
	c.JSON(http.StatusOK, gin.H{"ok_count": okCount, "fail_count": len(failed), "failed": failed})
}

type batchApproverUpdated struct {
	ID        string   `json:"id"`
	DBName    string   `json:"db_name"`
	Approvers []string `json:"approvers"`
}

// writeDatabaseApproversVerified 仅写 approvers 并回读核对 mustContain 均在结果中。
func (h *DatabaseHandler) writeDatabaseApproversVerified(id string, merged, mustContain []string) ([]string, error) {
	if err := h.Store.UpdateDatabaseApprovers(id, merged); err != nil {
		return nil, err
	}
	got, err := h.Store.GetDatabase(id)
	if err != nil {
		return nil, err
	}
	if got == nil {
		return nil, fmt.Errorf("写后回读为空")
	}
	if !approversContainAll(got.Approvers, mustContain) {
		return nil, fmt.Errorf("写后回读未包含期望审核人")
	}
	return got.Approvers, nil
}

var batchApproverRetryBackoff = []time.Duration{20 * time.Millisecond, 50 * time.Millisecond}

// BatchApprovers POST /databases/batch-approvers — 向所选库追加审核人（并集）；非本租户成员自动丢掉，不整批失败。
// 一次加载成员集、只更新 approvers、写后回读；单条失败最多再试 2 次（共 3 次）；有限并发。
func (h *DatabaseHandler) BatchApprovers(c *gin.Context) {
	var req batchDBACLReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	list, tid, ok := h.loadBatchDatabases(c, req.IDs)
	if !ok {
		return
	}
	members, err := loadTenantMemberUsernameSet(h.Store, tid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	add := uniqueTrimmedNames(req.Approvers)
	requested := len(list)
	var okCount, retried int64
	var mu sync.Mutex
	failed := make([]batchDBFail, 0)
	skipped := make([]batchDBFail, 0)
	updated := make([]batchApproverUpdated, 0, len(list))
	droppedSet := map[string]struct{}{}
	user := c.GetString(middleware.CtxUsername)
	start := time.Now()

	g, _ := errgroup.WithContext(c.Request.Context())
	g.SetLimit(batchApproverConcurrency)
	for i := range list {
		before := list[i]
		g.Go(func() error {
			it := before
			rowStart := time.Now()
			var lastErr error
			var finalApprovers []string
			var lastKeptAdd []string
			didRetry := false
			var localDropped []string
			for attempt := 0; attempt < 3; attempt++ {
				if attempt > 0 {
					didRetry = true
					if attempt-1 < len(batchApproverRetryBackoff) {
						time.Sleep(batchApproverRetryBackoff[attempt-1])
					}
					fresh, getErr := h.Store.GetDatabase(it.ID)
					if getErr != nil {
						lastErr = getErr
						break
					}
					if fresh == nil {
						lastErr = fmt.Errorf("库不存在")
						break
					}
					it = *fresh
				}
				merged, dropped, keptAdd := mergeDatabaseApproversWithSet(it.Approvers, add, members)
				lastKeptAdd = keptAdd
				localDropped = dropped
				finalApprovers, lastErr = h.writeDatabaseApproversVerified(it.ID, merged, keptAdd)
				if lastErr == nil {
					log.Printf("batch_approvers id=%s db=%s tid=%s attempt=%d ok kept_add=%v approvers=%v elapsed_ms=%d",
						it.ID, it.DBName, tid, attempt+1, keptAdd, finalApprovers, time.Since(rowStart).Milliseconds())
					break
				}
				log.Printf("batch_approvers id=%s db=%s tid=%s attempt=%d err=%v elapsed_ms=%d",
					it.ID, it.DBName, tid, attempt+1, lastErr, time.Since(rowStart).Milliseconds())
			}
			mu.Lock()
			for _, name := range localDropped {
				droppedSet[name] = struct{}{}
			}
			if didRetry {
				atomic.AddInt64(&retried, 1)
			}
			if lastErr != nil {
				failed = append(failed, batchDBFail{ID: it.ID, DBName: it.DBName, Message: lastErr.Error()})
				mu.Unlock()
				return nil
			}
			after := before
			after.Approvers = finalApprovers
			updated = append(updated, batchApproverUpdated{ID: it.ID, DBName: it.DBName, Approvers: finalApprovers})
			if len(add) > 0 && len(lastKeptAdd) == 0 {
				skipped = append(skipped, batchDBFail{ID: it.ID, DBName: it.DBName, Message: "无可追加的本租户成员"})
			} else {
				atomic.AddInt64(&okCount, 1)
			}
			mu.Unlock()
			_ = h.Store.AppendCmdbAudit(user, "update", "database", it.ID, "api", before, after)
			return nil
		})
	}
	_ = g.Wait()

	dropped := make([]string, 0, len(droppedSet))
	for name := range droppedSet {
		dropped = append(dropped, name)
	}
	sort.Strings(dropped)
	log.Printf("batch_approvers tenant=%s requested=%d ok=%d fail=%d skipped=%d retried=%d elapsed_ms=%d",
		tid, requested, okCount, len(failed), len(skipped), retried, time.Since(start).Milliseconds())
	c.JSON(http.StatusOK, gin.H{
		"requested":    requested,
		"ok_count":     okCount,
		"fail_count":   len(failed),
		"skip_count":   len(skipped),
		"failed":       failed,
		"skipped":      skipped,
		"dropped":      dropped,
		"updated":      updated,
		"retried":      retried,
		"resolved_tid": tid,
	})
}

// BatchRemoveApprovers POST /databases/batch-remove-approvers — 从所选库名单减去审核人；不在该库上则 skip；可撤空。
func (h *DatabaseHandler) BatchRemoveApprovers(c *gin.Context) {
	var req batchDBACLReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	remove := expandCommaJoinedNames(req.Approvers)
	if len(remove) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择要撤销的审核人"})
		return
	}
	list, tid, ok := h.loadBatchDatabases(c, req.IDs)
	if !ok {
		return
	}
	requested := len(list)
	var okCount, retried int64
	var mu sync.Mutex
	failed := make([]batchDBFail, 0)
	skipped := make([]batchDBFail, 0)
	updated := make([]batchApproverUpdated, 0, len(list))
	user := c.GetString(middleware.CtxUsername)
	start := time.Now()

	g, _ := errgroup.WithContext(c.Request.Context())
	g.SetLimit(batchApproverConcurrency)
	for i := range list {
		before := list[i]
		g.Go(func() error {
			it := before
			rowStart := time.Now()
			var lastErr error
			var finalApprovers []string
			var lastRemoved []string
			didRetry := false
			for attempt := 0; attempt < 3; attempt++ {
				if attempt > 0 {
					didRetry = true
					if attempt-1 < len(batchApproverRetryBackoff) {
						time.Sleep(batchApproverRetryBackoff[attempt-1])
					}
					fresh, getErr := h.Store.GetDatabase(it.ID)
					if getErr != nil {
						lastErr = getErr
						break
					}
					if fresh == nil {
						lastErr = fmt.Errorf("库不存在")
						break
					}
					it = *fresh
				}
				merged, removed, _ := subtractApprovers(it.Approvers, remove)
				lastRemoved = removed
				if len(removed) == 0 {
					finalApprovers = expandCommaJoinedNames(it.Approvers)
					if finalApprovers == nil {
						finalApprovers = []string{}
					}
					lastErr = nil
					break
				}
				finalApprovers, lastErr = h.writeDatabaseApproversVerified(it.ID, merged, nil)
				if lastErr == nil {
					log.Printf("batch_remove_approvers id=%s db=%s tid=%s attempt=%d ok removed=%v approvers=%v elapsed_ms=%d",
						it.ID, it.DBName, tid, attempt+1, removed, finalApprovers, time.Since(rowStart).Milliseconds())
					break
				}
				log.Printf("batch_remove_approvers id=%s db=%s tid=%s attempt=%d err=%v elapsed_ms=%d",
					it.ID, it.DBName, tid, attempt+1, lastErr, time.Since(rowStart).Milliseconds())
			}
			mu.Lock()
			if didRetry {
				atomic.AddInt64(&retried, 1)
			}
			if lastErr != nil {
				failed = append(failed, batchDBFail{ID: it.ID, DBName: it.DBName, Message: lastErr.Error()})
				mu.Unlock()
				return nil
			}
			after := before
			after.Approvers = finalApprovers
			updated = append(updated, batchApproverUpdated{ID: it.ID, DBName: it.DBName, Approvers: finalApprovers})
			if len(lastRemoved) == 0 {
				skipped = append(skipped, batchDBFail{ID: it.ID, DBName: it.DBName, Message: "所选审核人未出现在该库"})
			} else {
				atomic.AddInt64(&okCount, 1)
			}
			mu.Unlock()
			_ = h.Store.AppendCmdbAudit(user, "update", "database", it.ID, "api", before, after)
			return nil
		})
	}
	_ = g.Wait()

	log.Printf("batch_remove_approvers tenant=%s requested=%d ok=%d fail=%d skipped=%d retried=%d elapsed_ms=%d",
		tid, requested, okCount, len(failed), len(skipped), retried, time.Since(start).Milliseconds())
	c.JSON(http.StatusOK, gin.H{
		"requested":    requested,
		"ok_count":     okCount,
		"fail_count":   len(failed),
		"skip_count":   len(skipped),
		"failed":       failed,
		"skipped":      skipped,
		"updated":      updated,
		"retried":      retried,
		"resolved_tid": tid,
	})
}

// BatchAccessUsers POST /databases/batch-access-users — 覆盖所选私有库的可访问用户（须为同一租户成员）。
func (h *DatabaseHandler) BatchAccessUsers(c *gin.Context) {
	var req batchDBACLReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	list, tid, ok := h.loadBatchDatabases(c, req.IDs)
	if !ok {
		return
	}
	for _, it := range list {
		if !strings.EqualFold(strings.TrimSpace(it.Visibility), "private") {
			c.JSON(http.StatusBadRequest, gin.H{"message": "仅可对私有库批量设置可访问用户：" + it.DBName + " 为全局库"})
			return
		}
	}
	users := uniqueTrimmedNames(req.AccessUsers)
	if err := requireTenantMemberUsernames(h.Store, tid, users); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	h.saveBatch(c, list, func(it *store.Database) string {
		if len(users) == 0 && len(uniqueTrimmedNames(it.RoleIDs)) == 0 {
			return "私有库须至少保留一个可访问用户或角色"
		}
		it.AccessUsers = users
		return ""
	})
}

func (h *DatabaseHandler) Delete(c *gin.Context) {
	id := c.Param("id")
	exist, err := h.Store.GetDatabaseInTenant(id, effectiveListTenantID(h.Store, c))
	if err != nil || exist == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "数据库不存在"})
		return
	}
	if err := h.Store.DeleteDatabase(exist.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	_ = h.Store.AppendCmdbAudit(c.GetString(middleware.CtxUsername), "delete", "database", exist.ID, "api", exist, nil)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// DeleteBatch POST /databases/batch-delete — 批量删除已登记库，不删除实例。
func (h *DatabaseHandler) DeleteBatch(c *gin.Context) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(req.IDs))
	for _, id := range req.IDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "ids 必填"})
		return
	}
	scope := effectiveListTenantID(h.Store, c)
	user := c.GetString(middleware.CtxUsername)
	okCount := 0
	failed := make([]batchDBFail, 0)
	for _, id := range ids {
		exist, err := h.Store.GetDatabaseInTenant(id, scope)
		if err != nil {
			failed = append(failed, batchDBFail{ID: id, Message: err.Error()})
			continue
		}
		if exist == nil {
			failed = append(failed, batchDBFail{ID: id, Message: "数据库不存在"})
			continue
		}
		if err := h.Store.DeleteDatabase(exist.ID); err != nil {
			failed = append(failed, batchDBFail{ID: id, DBName: exist.DBName, Message: err.Error()})
			continue
		}
		okCount++
		_ = h.Store.AppendCmdbAudit(user, "delete", "database", exist.ID, "api", exist, nil)
	}
	c.JSON(http.StatusOK, gin.H{"ok_count": okCount, "fail_count": len(failed), "failed": failed})
}

type GlobalArgHandler struct {
	Store *store.DB
}

func (h *GlobalArgHandler) List(c *gin.Context) {
	list, err := h.Store.ListGlobalArgs()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []store.GlobalArg{}
	}
	filtered := list[:0]
	for i := range list {
		if list[i].Key == ArgQueryDataMaskColumns || store.IsJobManagedGlobalArg(list[i].Key) {
			continue
		}
		if store.IsFlashbackSecretArg(list[i].Key) || store.IsFlashbackRetiredRegionArg(list[i].Key) {
			continue
		}
		if store.IsMigrationOSSGlobalArg(list[i].Key) || list[i].Key == store.ArgUserWatermarkEnabled {
			continue
		}
		filtered = append(filtered, list[i])
	}
	list = filtered
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func bindGlobalArg(c *gin.Context) (key, value, desc string, ok bool) {
	var req struct {
		Key         string `json:"key"`
		Value       string `json:"value"`
		Description string `json:"description"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Key) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "key 必填"})
		return "", "", "", false
	}
	return strings.TrimSpace(req.Key), req.Value, req.Description, true
}

func rejectRetiredFlashbackArg(c *gin.Context, key string) bool {
	if store.IsFlashbackSecretArg(key) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "云厂商 AK/SK 请到「配置中心 → 基础设置 → 云账号」登记，并在实例上选择云账号"})
		return true
	}
	if store.IsFlashbackRetiredRegionArg(key) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "腾讯云地域请填写实例的云地域，或在云账号的地域列表中配置"})
		return true
	}
	if store.IsMigrationOSSGlobalArg(key) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "迁移 OSS 请到「配置中心 → 标签与连接 → 对象存储」按环境配置"})
		return true
	}
	if key == store.ArgUserWatermarkEnabled {
		c.JSON(http.StatusBadRequest, gin.H{"message": "用户水印请到「配置中心 → 基础设置 → 系统通知」开启"})
		return true
	}
	return false
}

func keepFlashbackSecret(db *store.DB, key, value string) string {
	if db == nil || !store.IsFlashbackSecretArg(key) {
		return value
	}
	if strings.TrimSpace(value) == "" || store.IsMaskedSecret(value) {
		if cur, err := db.GetGlobalArg(key); err == nil {
			return cur
		}
	}
	return value
}

func (h *GlobalArgHandler) Create(c *gin.Context) {
	key, value, desc, ok := bindGlobalArg(c)
	if !ok {
		return
	}
	if store.IsJobManagedGlobalArg(key) {
		c.JSON(http.StatusBadRequest, gin.H{
			"message": "调度相关参数请到「配置中心 → 监控运维 → 定时任务」修改（job=" + store.JobKeyForGlobalArg(key) + "）",
		})
		return
	}
	if key == ArgQueryDataMaskColumns {
		c.JSON(http.StatusBadRequest, gin.H{"message": queryMaskArgMessage})
		return
	}
	if rejectRetiredFlashbackArg(c, key) {
		return
	}
	if err := store.ValidateFlashbackDownloadArg(key, value); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	value = keepFlashbackSecret(h.Store, key, value)
	if err := h.Store.CreateGlobalArg(key, value, desc); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *GlobalArgHandler) Update(c *gin.Context) {
	key, value, desc, ok := bindGlobalArg(c)
	if !ok {
		return
	}
	if store.IsJobManagedGlobalArg(key) {
		c.JSON(http.StatusBadRequest, gin.H{
			"message": "调度相关参数请到「配置中心 → 监控运维 → 定时任务」修改（job=" + store.JobKeyForGlobalArg(key) + "）",
		})
		return
	}
	if key == ArgQueryDataMaskColumns {
		c.JSON(http.StatusBadRequest, gin.H{"message": queryMaskArgMessage})
		return
	}
	if rejectRetiredFlashbackArg(c, key) {
		return
	}
	if err := store.ValidateFlashbackDownloadArg(key, value); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	value = keepFlashbackSecret(h.Store, key, value)
	if err := h.Store.SetGlobalArg(key, value, desc); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *GlobalArgHandler) Delete(c *gin.Context) {
	key := strings.TrimSpace(c.Param("key"))
	if key == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "key 必填"})
		return
	}
	if store.IsJobManagedGlobalArg(key) {
		c.JSON(http.StatusBadRequest, gin.H{
			"message": "调度相关参数请到「配置中心 → 监控运维 → 定时任务」修改（job=" + store.JobKeyForGlobalArg(key) + "）",
		})
		return
	}
	if key == ArgQueryDataMaskColumns {
		c.JSON(http.StatusBadRequest, gin.H{"message": queryMaskArgMessage})
		return
	}
	if rejectRetiredFlashbackArg(c, key) {
		return
	}
	if err := h.Store.DeleteGlobalArg(key); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
