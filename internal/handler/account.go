package handler

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/middleware"
	"auto-dba/internal/secret"
	"auto-dba/internal/store"
)

type AccountHandler struct {
	Store  *store.DB
	Secret string
}

func redactAccount(it *store.DBAccount) {
	if it == nil {
		return
	}
	it.PasswordSet = strings.TrimSpace(it.Password) != ""
	it.Password = ""
}

func enrichAccount(st *store.DB, it *store.DBAccount) {
	if it == nil || it.InstanceID == "" {
		return
	}
	inst, _ := st.GetInstance(it.InstanceID)
	if inst == nil {
		return
	}
	it.InstanceName = inst.Name
	it.Host = inst.Host
	it.Port = inst.Port
	it.DomainName = accountBoundDomains(lookupAccountDatabase(st, it), inst)
	if it.DBType == "" {
		it.DBType = inst.DBType
	}
	if it.IDC == "" {
		it.IDC = inst.IDC
	}
}

func enrichAccounts(ctx context.Context, st *store.DB, list []store.DBAccount) {
	if st == nil || len(list) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var instIDs, dbIDs, nameInstIDs []string
	for i := range list {
		if id := strings.TrimSpace(list[i].InstanceID); id != "" {
			instIDs = append(instIDs, id)
		}
		if id := strings.TrimSpace(list[i].DatabaseID); id != "" {
			dbIDs = append(dbIDs, id)
			continue
		}
		if strings.TrimSpace(list[i].DBName) != "" && strings.TrimSpace(list[i].InstanceID) != "" {
			nameInstIDs = append(nameInstIDs, list[i].InstanceID)
		}
	}
	insts, _ := st.GetInstancesByIDsPageContext(ctx, instIDs)
	dbs, _ := st.GetDatabasesByIDsContext(ctx, dbIDs)
	byInst, _ := st.DatabasesByInstanceIDsContext(ctx, nameInstIDs)
	for i := range list {
		it := &list[i]
		inst := insts[it.InstanceID]
		var db *store.Database
		if id := strings.TrimSpace(it.DatabaseID); id != "" {
			db = dbs[id]
		} else if name := strings.TrimSpace(it.DBName); name != "" {
			for j := range byInst[it.InstanceID] {
				if byInst[it.InstanceID][j].DBName == name {
					db = &byInst[it.InstanceID][j]
					break
				}
			}
		}
		if inst != nil {
			it.InstanceName = inst.Name
			it.Host = inst.Host
			it.Port = inst.Port
			if it.DBType == "" {
				it.DBType = inst.DBType
			}
			if it.IDC == "" {
				it.IDC = inst.IDC
			}
		}
		it.DomainName = accountBoundDomains(db, inst)
	}
}

func lookupAccountDatabase(st *store.DB, it *store.DBAccount) *store.Database {
	if st == nil || it == nil {
		return nil
	}
	if id := strings.TrimSpace(it.DatabaseID); id != "" {
		if db, err := st.GetDatabase(id); err == nil && db != nil {
			return db
		}
	}
	if name := strings.TrimSpace(it.DBName); name != "" {
		if db, err := st.FindDatabase(it.InstanceID, name); err == nil && db != nil {
			return db
		}
	}
	return nil
}

// accountBoundDomains 与已登记库展示一致：库 domains，其次 tags 的 domain=。
// 库已有绑定时不带实例上的其它域名。库本身未绑定时才回退实例主域名。
func accountBoundDomains(db *store.Database, inst *store.Instance) string {
	seen := map[string]struct{}{}
	var out []string
	add := func(raw string) {
		v := strings.TrimSpace(raw)
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	if db != nil {
		for _, d := range db.Domains {
			add(d)
		}
		for _, raw := range db.Tags {
			t := strings.TrimSpace(raw)
			i := strings.Index(t, "=")
			if i <= 0 {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(t[:i]), "domain") {
				add(t[i+1:])
			}
		}
	}
	if len(out) == 0 && inst != nil {
		add(inst.DomainName)
	}
	return strings.Join(out, ", ")
}

func (h *AccountHandler) enrichAccountTenants(list []store.DBAccount) {
	names := map[string]string{}
	if ts, err := h.Store.ListTenants(); err == nil {
		for _, t := range ts {
			n := t.Name
			if n == "" {
				n = t.Code
			}
			names[t.ID] = n
		}
	}
	for i := range list {
		if n := names[list[i].TenantID]; n != "" {
			list[i].TenantName = n
		}
	}
}

func (h *AccountHandler) List(c *gin.Context) {
	list, err := h.Store.ListAccountsInTenant(effectiveListTenantID(h.Store, c), c.Query("db_type"), c.Query("idc"), c.Query("instance_id"), c.Query("q"))
	if writeListErr(c, err) {
		return
	}
	enrichAccounts(c.Request.Context(), h.Store, list)
	if c.Request.Context().Err() != nil {
		return
	}
	for i := range list {
		redactAccount(&list[i])
	}
	if auditScope(h.Store, c) {
		h.enrichAccountTenants(list)
	}
	c.JSON(http.StatusOK, gin.H{"data": list, "audit_scope": auditScope(h.Store, c)})
}

func (h *AccountHandler) Get(c *gin.Context) {
	it, err := h.Store.GetAccountInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "账号不存在"})
		return
	}
	enrichAccount(h.Store, it)
	out := *it
	redactAccount(&out)
	if c.Query("view_credential") == "1" || c.Query("view_credential") == "true" {
		if !h.allowViewCredential(c, it) {
			return
		}
		plain, err := secret.Decrypt(h.Secret, it.Password)
		if err != nil {
			h.recordCredAudit(c, it, false, "decrypt failed")
			c.JSON(http.StatusInternalServerError, gin.H{"message": "密码解密失败"})
			return
		}
		h.recordCredAudit(c, it, true, "")
		c.JSON(http.StatusOK, gin.H{"data": out, "real_password": plain})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func (h *AccountHandler) allowViewCredential(c *gin.Context, it *store.DBAccount) bool {
	// PAT 查询通道不回传平台登记的密码，不论令牌是否带 credential。
	if middleware.IsPATAuth(c) {
		h.recordCredAudit(c, it, false, "pat cannot view credential")
		c.JSON(http.StatusForbidden, gin.H{"message": "查询接口不提供平台登记的密码", "code": "credential_scope_denied"})
		return false
	}
	if h.Store.HardenViewCredential() {
		uid := middleware.UserID(c)
		ok, err := h.Store.UserHasURN(uid, store.URNAccountsViewCred)
		if err != nil || !ok {
			// 兼容：持有账号管理侧栏也可（避免角色未配动作 URN 时全员被挡）；平台 admin 已由 UserHasURN 短路
			ok2, _ := h.Store.UserHasURN(uid, "um.sidebar.config-accounts")
			if !ok2 {
				h.recordCredAudit(c, it, false, "missing view_credential urn")
				c.JSON(http.StatusForbidden, gin.H{
					"message":      "无查看密码权限",
					"code":         "credential_forbidden",
					"required_urn": store.URNAccountsViewCred,
				})
				return false
			}
		}
	}
	if h.Store.HardenStepUp() && !store.HasValidStepUp(middleware.UserID(c)) {
		h.recordCredAudit(c, it, false, "step_up required")
		c.JSON(http.StatusForbidden, gin.H{
			"message": "查看密码需二次验证",
			"code":    "step_up_required",
		})
		return false
	}
	return true
}

func (h *AccountHandler) recordCredAudit(c *gin.Context, it *store.DBAccount, ok bool, msg string) {
	if h.Store == nil {
		return
	}
	target := ""
	aid, iid := "", ""
	if it != nil {
		aid = it.ID
		iid = it.InstanceID
		target = strings.TrimSpace(it.Username) + "@" + strings.TrimSpace(it.DBName)
	}
	err := h.Store.CreateCredentialAudit(&store.CredentialAudit{
		UserID: middleware.UserID(c), Username: middleware.Username(c),
		AccountID: aid, InstanceID: iid, Target: target,
		Success: ok, Message: msg, IP: clientLoginIP(c), UserAgent: c.Request.UserAgent(),
		ClientType: middleware.ClientType(c),
	})
	if err != nil {
		log.Printf("credential audit: %v", err)
	}
}

type accountSaveReq struct {
	InstanceID  string   `json:"instance_id"`
	DatabaseID  string   `json:"database_id"`
	DBName      string   `json:"db_name"`
	DBType      string   `json:"db_type"`
	IDC         string   `json:"idc"`
	Username    string   `json:"username"`
	Password    string   `json:"password"`
	Permissions []string `json:"permissions"`
	Description string   `json:"description"`
}

func (h *AccountHandler) fillFromInstance(it *store.DBAccount) error {
	if it.InstanceID == "" {
		return nil
	}
	inst, err := h.Store.GetInstanceInTenant(it.InstanceID, it.TenantID)
	if err != nil {
		return err
	}
	if inst == nil {
		return errAccountInstanceMissing
	}
	if it.DBType == "" {
		it.DBType = inst.DBType
	}
	if it.IDC == "" {
		it.IDC = inst.IDC
	}
	if it.DatabaseID == "" && it.DBName != "" {
		if rec, _ := h.Store.FindDatabase(it.InstanceID, it.DBName); rec != nil {
			it.DatabaseID = rec.ID
		}
	}
	return nil
}

var errAccountInstanceMissing = errString("实例不存在")

type errString string

func (e errString) Error() string { return string(e) }

func (h *AccountHandler) Create(c *gin.Context) {
	var req accountSaveReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.DBName = strings.TrimSpace(req.DBName)
	if req.Username == "" || req.InstanceID == "" || req.DBName == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "实例、数据库、用户名必填"})
		return
	}
	plain := strings.TrimSpace(req.Password)
	if plain == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "登记账号必须填写现有密码"})
		return
	}
	enc, err := secret.Encrypt(h.Secret, plain)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "密码加密失败"})
		return
	}
	it := &store.DBAccount{
		TenantID:    middleware.TenantID(c),
		InstanceID:  req.InstanceID,
		DatabaseID:  req.DatabaseID,
		DBName:      req.DBName,
		DBType:      req.DBType,
		IDC:         req.IDC,
		Username:    req.Username,
		Password:    enc,
		Permissions: req.Permissions,
		Description: req.Description,
		CreatedBy:   middleware.Username(c),
		UpdatedBy:   middleware.Username(c),
	}
	if err := h.fillFromInstance(it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if exist, _ := h.Store.FindAccount(it.InstanceID, it.Username, it.DBName); exist != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "该实例下已存在同名账号"})
		return
	}
	if err := h.Store.CreateAccount(it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "创建失败: " + err.Error()})
		return
	}
	enrichAccount(h.Store, it)
	redactAccount(it)
	payload := gin.H{"data": it}
	// 加固开启时不在创建响应回传明文，避免 MCP/脚本截获；前端可再调 view_credential
	if !h.Store.HardenViewCredential() {
		payload["real_password"] = plain
	}
	c.JSON(http.StatusOK, payload)
}

func (h *AccountHandler) Update(c *gin.Context) {
	exist, err := h.Store.GetAccountInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || exist == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "账号不存在"})
		return
	}
	var req accountSaveReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if strings.TrimSpace(req.Username) != "" {
		exist.Username = strings.TrimSpace(req.Username)
	}
	if strings.TrimSpace(req.DBName) != "" {
		exist.DBName = strings.TrimSpace(req.DBName)
	}
	if req.InstanceID != "" {
		exist.InstanceID = req.InstanceID
	}
	if req.DatabaseID != "" {
		exist.DatabaseID = req.DatabaseID
	}
	if req.DBType != "" {
		exist.DBType = req.DBType
	}
	if req.IDC != "" {
		exist.IDC = req.IDC
	}
	if req.Permissions != nil {
		exist.Permissions = req.Permissions
	}
	exist.Description = req.Description
	exist.UpdatedBy = middleware.Username(c)
	if strings.TrimSpace(req.Password) != "" {
		enc, err := secret.Encrypt(h.Secret, req.Password)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "密码加密失败"})
			return
		}
		exist.Password = enc
	}
	if err := h.fillFromInstance(exist); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := h.Store.UpdateAccount(exist); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	enrichAccount(h.Store, exist)
	redactAccount(exist)
	c.JSON(http.StatusOK, gin.H{"data": exist})
}

func (h *AccountHandler) Delete(c *gin.Context) {
	exist, err := h.Store.GetAccountInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || exist == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "账号不存在"})
		return
	}
	if err := h.Store.DeleteAccount(exist.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
