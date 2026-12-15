package ddlsvc

import (
	"sort"
	"strings"
)

const (
	CodeOK             = ""
	CodeSplit          = "split"
	CodeManyAnchors    = "many"
	CodeAnchorRetired  = "retired"
	CodeAnchorMissing  = "missing"
	CodeAnchorDenied   = "denied"
	CodeAnchorMismatch = "mismatch"
	CodeNeedService    = "need"
	CodeBadService     = "bad"
)

// Known 是已经记下或可供选择的服务。
type Known struct {
	Name    string
	Active  bool
	Granted bool
	Found   bool
}

// Outcome 是一次 DDL 要不要保存服务号。
type Outcome struct {
	Required bool
	Locked   bool
	SaveID   string
	Name     string
	Code     string
}

// RequiringTenants 按出现顺序返回打开了开关的归属租户，去掉空值和重复。
func RequiringTenants(ownerIDs []string, require func(string) bool) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, id := range ownerIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		if require != nil && require(id) {
			out = append(out, id)
		}
	}
	return out
}

// SplitServiceIDs 把逗号分隔的服务号拆开、去重并按号排序。单个旧服务号仍是一项。
func SplitServiceIDs(raw string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, ok := seen[part]; ok {
			continue
		}
		seen[part] = struct{}{}
		out = append(out, part)
	}
	sort.Strings(out)
	return out
}

// NormalizeServiceSet 把一组服务号收成稳定的逗号串。
func NormalizeServiceSet(raw string) string {
	return strings.Join(SplitServiceIDs(raw), ",")
}

// Choose 决定新提交要保存的服务号。requested 为空表示调用方还没选。
// anchors 是同一逻辑 SHA 上已经写下的服务号，一组里多个号用逗号分隔。
func Choose(requiring []string, anchors []string, requested string, known func(string) Known) Outcome {
	requested = NormalizeServiceSet(requested)
	if len(requiring) == 0 {
		return Outcome{}
	}
	if len(requiring) > 1 {
		return Outcome{Required: true, Code: CodeSplit}
	}
	sets := distinctSets(anchors)
	if len(sets) > 1 {
		return Outcome{Required: true, Code: CodeManyAnchors}
	}
	if len(sets) == 1 {
		id := sets[0]
		name, code := inspectSet(id, known, true)
		out := Outcome{Required: true, Locked: true, Name: name, Code: code}
		if code == CodeOK && requested != "" && requested != id {
			out.Code = CodeAnchorMismatch
		}
		if out.Code == CodeOK || out.Code == CodeAnchorMismatch {
			out.SaveID = id
		}
		return out
	}
	if requested == "" {
		return Outcome{Required: true, Code: CodeNeedService}
	}
	name, code := inspectSet(requested, known, false)
	if code != CodeOK {
		return Outcome{Required: true, Code: code, Name: name}
	}
	return Outcome{Required: true, SaveID: requested, Name: name}
}

// ReviseServiceID 驳回改版时对齐服务号。逻辑 SHA 没变，或新语句没有恰好一组可用服务时，保留原号。
func ReviseServiceID(oldSHA, newSHA, current string, anchors []string, usable func(string) bool) string {
	current = NormalizeServiceSet(current)
	if strings.TrimSpace(newSHA) == "" || newSHA == oldSHA {
		return current
	}
	sets := distinctSets(anchors)
	if len(sets) != 1 || !setUsable(sets[0], usable) {
		return current
	}
	return sets[0]
}

func inspectSet(set string, known func(string) Known, anchored bool) (string, string) {
	ids := SplitServiceIDs(set)
	var names []string
	code := CodeOK
	for _, id := range ids {
		k := Known{}
		if known != nil {
			k = known(id)
		}
		if k.Name != "" {
			names = append(names, k.Name)
		}
		next := CodeOK
		switch {
		case !k.Found:
			if anchored {
				next = CodeAnchorMissing
			} else {
				next = CodeBadService
			}
		case !k.Active:
			if anchored {
				next = CodeAnchorRetired
			} else {
				next = CodeBadService
			}
		case !k.Granted:
			if anchored {
				next = CodeAnchorDenied
			} else {
				next = CodeBadService
			}
		}
		if code == CodeOK && next != CodeOK {
			code = next
		}
	}
	return strings.Join(names, "、"), code
}

func setUsable(set string, usable func(string) bool) bool {
	ids := SplitServiceIDs(set)
	if len(ids) == 0 || usable == nil {
		return false
	}
	for _, id := range ids {
		if !usable(id) {
			return false
		}
	}
	return true
}

func distinctSets(ids []string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, id := range ids {
		id = NormalizeServiceSet(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
