package ddlsvc

import "testing"

func know(items map[string]Known) func(string) Known {
	return func(id string) Known {
		if k, ok := items[id]; ok {
			return k
		}
		return Known{}
	}
}

func TestChooseIgnoresServiceWhenNoTenantRequires(t *testing.T) {
	out := Choose(nil, []string{"svc-a"}, "svc-b", know(nil))
	if out.Required || out.SaveID != "" || out.Code != CodeOK {
		t.Fatalf("got %+v", out)
	}
}

func TestChooseSplitsMultipleOwners(t *testing.T) {
	out := Choose([]string{"a", "b"}, nil, "svc", know(nil))
	if out.Code != CodeSplit {
		t.Fatalf("got %+v", out)
	}
}

func TestChooseRequiresGrantedActiveService(t *testing.T) {
	known := know(map[string]Known{
		"ok":  {Name: "订单", Active: true, Granted: true, Found: true},
		"off": {Name: "旧", Active: false, Granted: true, Found: true},
	})
	if out := Choose([]string{"a"}, nil, "", known); out.Code != CodeNeedService {
		t.Fatalf("empty: %+v", out)
	}
	if out := Choose([]string{"a"}, nil, "missing", known); out.Code != CodeBadService {
		t.Fatalf("missing: %+v", out)
	}
	if out := Choose([]string{"a"}, nil, "off", known); out.Code != CodeBadService {
		t.Fatalf("retired: %+v", out)
	}
	out := Choose([]string{"a"}, nil, "ok", known)
	if out.Code != CodeOK || out.SaveID != "ok" || !out.Required {
		t.Fatalf("ok: %+v", out)
	}
}

func TestChooseLocksAnchor(t *testing.T) {
	known := know(map[string]Known{
		"svc":   {Name: "订单", Active: true, Granted: true, Found: true},
		"other": {Name: "别的", Active: true, Granted: true, Found: true},
	})
	out := Choose([]string{"a"}, []string{"svc", "svc"}, "", known)
	if out.Code != CodeOK || out.SaveID != "svc" || !out.Locked {
		t.Fatalf("lock: %+v", out)
	}
	out = Choose([]string{"a"}, []string{"svc"}, "other", known)
	if out.Code != CodeAnchorMismatch || out.SaveID != "svc" || out.Name != "订单" {
		t.Fatalf("mismatch: %+v", out)
	}
}

func TestChooseRejectsUnusableAnchor(t *testing.T) {
	out := Choose([]string{"a"}, []string{"gone"}, "other", know(nil))
	if out.Code != CodeAnchorMissing || !out.Locked {
		t.Fatalf("missing: %+v", out)
	}
	out = Choose([]string{"a"}, []string{"old"}, "", know(map[string]Known{
		"old": {Name: "订单", Found: true, Granted: true},
	}))
	if out.Code != CodeAnchorRetired || out.Name != "订单" {
		t.Fatalf("retired: %+v", out)
	}
	out = Choose([]string{"a"}, []string{"old"}, "", know(map[string]Known{
		"old": {Name: "订单", Found: true, Active: true},
	}))
	if out.Code != CodeAnchorDenied {
		t.Fatalf("denied: %+v", out)
	}
}

func TestChooseRejectsManyAnchors(t *testing.T) {
	out := Choose([]string{"a"}, []string{"a", "b"}, "a", know(nil))
	if out.Code != CodeManyAnchors {
		t.Fatalf("got %+v", out)
	}
}

func TestReviseKeepsIDUnlessNewSHAHasOneUsable(t *testing.T) {
	if got := ReviseServiceID("same", "same", "keep", []string{"other"}, func(string) bool { return true }); got != "keep" {
		t.Fatalf("same sha: %s", got)
	}
	if got := ReviseServiceID("old", "new", "keep", nil, func(string) bool { return true }); got != "keep" {
		t.Fatalf("none: %s", got)
	}
	if got := ReviseServiceID("old", "new", "keep", []string{"a", "b"}, func(string) bool { return true }); got != "keep" {
		t.Fatalf("many: %s", got)
	}
	if got := ReviseServiceID("old", "new", "keep", []string{"a"}, func(string) bool { return false }); got != "keep" {
		t.Fatalf("unusable: %s", got)
	}
	if got := ReviseServiceID("old", "new", "keep", []string{"a"}, func(string) bool { return true }); got != "a" {
		t.Fatalf("align: %s", got)
	}
}

func TestChooseSetMustMatchAnchor(t *testing.T) {
	known := know(map[string]Known{
		"a": {Name: "订单", Active: true, Granted: true, Found: true},
		"b": {Name: "支付", Active: true, Granted: true, Found: true},
	})
	out := Choose([]string{"t"}, []string{"b,a", "a,b"}, "b,a", known)
	if out.Code != CodeOK || out.SaveID != "a,b" || !out.Locked || out.Name != "订单、支付" {
		t.Fatalf("same set: %+v", out)
	}
	out = Choose([]string{"t"}, []string{"a"}, "a,b", known)
	if out.Code != CodeAnchorMismatch || out.SaveID != "a" || out.Name != "订单" {
		t.Fatalf("mismatch: %+v", out)
	}
	out = Choose([]string{"t"}, nil, "b,a", known)
	if out.Code != CodeOK || out.SaveID != "a,b" || out.Locked {
		t.Fatalf("new set: %+v", out)
	}
	out = Choose([]string{"t"}, []string{"a", "a,b"}, "a", known)
	if out.Code != CodeManyAnchors {
		t.Fatalf("many sets: %+v", out)
	}
	out = Choose([]string{"t"}, []string{"svc"}, "", know(map[string]Known{
		"svc": {Name: "订单", Active: true, Granted: true, Found: true},
	}))
	if out.Code != CodeOK || out.SaveID != "svc" || !out.Locked {
		t.Fatalf("old single: %+v", out)
	}
}

func TestRequiringTenantsDedupes(t *testing.T) {
	got := RequiringTenants([]string{"", "a", "a", "b", "c"}, func(id string) bool { return id != "b" })
	if len(got) != 2 || got[0] != "a" || got[1] != "c" {
		t.Fatalf("got %#v", got)
	}
}
