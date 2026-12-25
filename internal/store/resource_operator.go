package store

// ResourceOperator 只用于资源管理，不能据此授予平台角色、审批或用户管理权限。
func (d *DB) ResourceOperator(userID string) bool {
	if d == nil || userID == "" {
		return false
	}
	u, err := d.GetUserByID(userID)
	if err != nil || u == nil || u.IsLoginBlocked() {
		return false
	}
	if d.IsPlatformResourceApplyReviewer(userID, u.Username) {
		return true
	}
	t, err := d.GetTenantByCode(DBATenantCode)
	if err != nil || t == nil {
		return false
	}
	ok, err := d.IsActiveTenantMember(t.ID, userID)
	return err == nil && ok
}

func ResourceOperatorURN(urn string) bool {
	switch urn {
	case URNSidebarTenants, URNTenantsGrants, URNTenantsImpersonate,
		URNSidebarConfigServices, URNBizServicesCreate, URNBizServicesEdit, URNBizServicesDelete, URNBizServicesGrant, URNBizServicesSync,
		"um.sidebar.config-instances", URNInstancesCreate, URNInstancesEdit, URNInstancesDelete,
		"um.sidebar.config-databases", URNDatabasesCreate, URNDatabasesEdit, URNDatabasesDelete,
		"um.sidebar.config-connectors", URNConnectorsCreate, URNConnectorsEdit, URNConnectorsDelete,
		URNSidebarConfigDomains, URNDomainsEdit, URNDomainsDelete, URNDomainsSync, "um.sidebar.ops-cluster-deploy":
		return true
	}
	return false
}

func (a *UserAccess) addResourceMenus(all []Menu, enabledOnly bool, delegated bool) {
	allow := map[string]bool{}
	var collect func([]MenuNode)
	collect = func(nodes []MenuNode) {
		for _, n := range nodes {
			allow[n.ID] = true
			collect(n.Children)
		}
	}
	if !delegated {
		collect(a.Menus)
	} else {
		a.Permissions = nil
		a.PlatformPermissions = nil
	}
	seen := map[string]bool{}
	for _, p := range a.Permissions {
		seen[p] = true
	}
	for _, p := range a.PlatformPermissions {
		seen[p] = true
	}
	for _, m := range all {
		reviewMenu := a.ticketReviewer && (m.URN == "um.sidebar.ops-tickets" || m.URN == "um.sidebar.ops-dashboard")
		if !m.Enabled || (!ResourceOperatorURN(m.URN) && !reviewMenu) {
			continue
		}
		allow[m.ID] = true
		if seen[m.URN] {
			continue
		}
		seen[m.URN] = true
		if IsPlatformURN(m.URN) {
			a.PlatformPermissions = append(a.PlatformPermissions, m.URN)
		} else {
			a.Permissions = append(a.Permissions, m.URN)
		}
	}
	a.Menus = filterMenuTreeByAllow(all, allow, enabledOnly)
}
