package store

import (
	"encoding/json"
	"strings"
)

// 实例管理里每种数据库类型单独授权。URN 挂在「实例管理」下，不参与工单、查询等对实例列表的读取。
const InstanceTypeURNPrefix = "um.action.instances.type."

// InstanceTypeOption 全局参数 ticket_instance_types 里的一项。
type InstanceTypeOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func InstanceTypeURN(value string) string {
	v := normalizeInstanceTypeValue(value)
	if v == "" {
		return ""
	}
	return InstanceTypeURNPrefix + v
}

func InstanceTypeMenuID(value string) string {
	v := normalizeInstanceTypeValue(value)
	if v == "" {
		return ""
	}
	return "m-act-inst-type-" + v
}

func normalizeInstanceTypeValue(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ListTicketInstanceTypes 读取全局参数里的实例类型。解析失败时返回空列表，避免把配置页打成错误页。
func (d *DB) ListTicketInstanceTypes() ([]InstanceTypeOption, error) {
	raw, err := d.GetGlobalArg("ticket_instance_types")
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil, err
	}
	var items []InstanceTypeOption
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, nil
	}
	out := make([]InstanceTypeOption, 0, len(items))
	for _, it := range items {
		it.Value = strings.TrimSpace(it.Value)
		if normalizeInstanceTypeValue(it.Value) == "" {
			continue
		}
		if strings.TrimSpace(it.Label) == "" {
			it.Label = it.Value
		}
		out = append(out, it)
	}
	return out, nil
}

// InstanceTypeMenusSeeded 任一类型动作菜单已写入，即按授权过滤；都没有时保持升级前的全部可见。
func (d *DB) InstanceTypeMenusSeeded(types []InstanceTypeOption) (bool, error) {
	for _, t := range types {
		id := InstanceTypeMenuID(t.Value)
		if id == "" {
			continue
		}
		m, err := d.GetMenu(id)
		if err != nil {
			return false, err
		}
		if m != nil && m.Enabled {
			return true, nil
		}
	}
	return false, nil
}

// VisibleInstanceTypesForUser 返回当前用户可管理的类型，以及完整目录。
func (d *DB) VisibleInstanceTypesForUser(userID string) (allowed, catalog []InstanceTypeOption, err error) {
	catalog, err = d.ListTicketInstanceTypes()
	if err != nil {
		return nil, nil, err
	}
	seeded, err := d.InstanceTypeMenusSeeded(catalog)
	if err != nil {
		return nil, nil, err
	}
	if !seeded {
		return append([]InstanceTypeOption{}, catalog...), catalog, nil
	}
	granted := map[string]bool{}
	for _, t := range catalog {
		ok, err := d.UserHasURN(userID, InstanceTypeURN(t.Value))
		if err != nil {
			return nil, nil, err
		}
		if ok {
			granted[normalizeInstanceTypeValue(t.Value)] = true
		}
	}
	return VisibleInstanceTypes(catalog, granted, false), catalog, nil
}

// VisibleInstanceTypes 按授权筛类型。
// unrestricted 为管理员，或类型菜单尚未写入（老库升级前），此时保持全部可见。
// 菜单已存在时，只返回 granted 里为 true 的类型；全部收回则返回空。
func VisibleInstanceTypes(all []InstanceTypeOption, granted map[string]bool, unrestricted bool) []InstanceTypeOption {
	if unrestricted {
		out := make([]InstanceTypeOption, len(all))
		copy(out, all)
		return out
	}
	out := make([]InstanceTypeOption, 0, len(all))
	for _, t := range all {
		if granted[normalizeInstanceTypeValue(t.Value)] {
			out = append(out, t)
		}
	}
	return out
}
