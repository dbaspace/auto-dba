package store

import (
	"fmt"
	"strings"
)

// GrantResourceOption 跨租户授权资源下拉项。
type GrantResourceOption struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Disabled bool   `json:"disabled,omitempty"`
}

// ListGrantResources 列出资源方租户下可授权资源（供租户管理授权弹窗）。
func (d *DB) ListGrantResources(tenantID, resourceType string) ([]GrantResourceOption, error) {
	tenantID = strings.TrimSpace(tenantID)
	resourceType = strings.TrimSpace(resourceType)
	if tenantID == "" {
		return nil, fmt.Errorf("租户必填")
	}
	switch resourceType {
	case ResourceTypeBizService:
		rows, err := d.Query(`SELECT id,name,code,status FROM tbl_biz_services WHERE tenant_id=? ORDER BY name,code,id`, tenantID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []GrantResourceOption
		for rows.Next() {
			var r GrantResourceOption
			var code, status string
			if err := rows.Scan(&r.ID, &r.Label, &code, &status); err != nil {
				return nil, err
			}
			if code != "" && code != r.Label {
				r.Label += "（" + code + "）"
			}
			if status != BizServiceActive {
				r.Disabled = true
				r.Label += " · 已停用"
			}
			out = append(out, r)
		}
		return out, rows.Err()
	case "instance":
		list, err := d.ListInstancesInTenant(tenantID, "", "")
		if err != nil {
			return nil, err
		}
		out := make([]GrantResourceOption, 0, len(list))
		for _, it := range list {
			label := strings.TrimSpace(it.Name)
			if label == "" {
				label = it.ID
			}
			if host := strings.TrimSpace(it.DomainName); host != "" {
				label = fmt.Sprintf("%s (%s:%d)", label, host, it.Port)
			}
			out = append(out, GrantResourceOption{ID: it.ID, Label: label})
		}
		return out, nil
	case "database":
		list, err := d.ListDatabasesInTenant(tenantID, "", "")
		if err != nil {
			return nil, err
		}
		instNames := map[string]string{}
		out := make([]GrantResourceOption, 0, len(list))
		for _, it := range list {
			iname := instNames[it.InstanceID]
			if iname == "" {
				if inst, _ := d.GetInstance(it.InstanceID); inst != nil {
					iname = inst.Name
					instNames[it.InstanceID] = iname
				}
			}
			label := strings.TrimSpace(it.DBName)
			if label == "" {
				label = it.ID
			}
			if iname != "" {
				label = fmt.Sprintf("%s @ %s", label, iname)
			}
			out = append(out, GrantResourceOption{ID: it.ID, Label: label})
		}
		return out, nil
	case "sr_cluster":
		list, err := d.ListSrClustersInTenant(tenantID, "")
		if err != nil {
			return nil, err
		}
		out := make([]GrantResourceOption, 0, len(list))
		for _, it := range list {
			label := strings.TrimSpace(it.Name)
			if label == "" {
				label = it.ID
			}
			out = append(out, GrantResourceOption{ID: it.ID, Label: label})
		}
		return out, nil
	case "db_deploy_cluster":
		list, err := d.ListDbDeployClustersInTenant(tenantID, "")
		if err != nil {
			return nil, err
		}
		out := make([]GrantResourceOption, 0, len(list))
		for _, it := range list {
			label := strings.TrimSpace(it.Name)
			if label == "" {
				label = it.ID
			}
			if eng := strings.TrimSpace(it.Engine); eng != "" {
				label = fmt.Sprintf("%s (%s)", label, eng)
			}
			out = append(out, GrantResourceOption{ID: it.ID, Label: label})
		}
		return out, nil
	case "domain":
		list, err := d.ListAccessDomainsInTenant(tenantID, "", "", "")
		if err != nil {
			return nil, err
		}
		out := make([]GrantResourceOption, 0, len(list))
		for _, it := range list {
			label := strings.TrimSpace(it.Domain)
			if label == "" {
				label = it.ID
			}
			if t := strings.TrimSpace(it.DBType); t != "" {
				label = fmt.Sprintf("%s (%s)", label, t)
			}
			out = append(out, GrantResourceOption{ID: it.ID, Label: label})
		}
		return out, nil
	case "connector":
		list, err := d.ListConnectorsInTenant(tenantID, "")
		if err != nil {
			return nil, err
		}
		out := make([]GrantResourceOption, 0, len(list))
		for _, it := range list {
			label := strings.TrimSpace(it.DBZHost)
			if label == "" {
				label = it.ID
			}
			if env := strings.TrimSpace(it.Env); env != "" {
				label = fmt.Sprintf("%s (%s)", label, env)
			}
			out = append(out, GrantResourceOption{ID: it.ID, Label: label})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("不支持的资源类型 %s", resourceType)
	}
}

// ActiveServiceCountsByOwner 只统计实际拥有的在用服务，不计入其他租户共享的服务。
func (d *DB) ActiveServiceCountsByOwner() (map[string]int, error) {
	rows, err := d.Query(`SELECT tenant_id, COUNT(*) FROM tbl_biz_services WHERE status=? AND tenant_id<>'' GROUP BY tenant_id`, BizServiceActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		counts[id] = n
	}
	return counts, rows.Err()
}
