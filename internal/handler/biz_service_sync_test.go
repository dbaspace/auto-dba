package handler

import "testing"

func TestSyncNamespaces(t *testing.T) {
	ns, msg := syncNamespaces("", nil, true)
	if msg != "" || ns != nil {
		t.Fatalf("all: %#v %s", ns, msg)
	}
	ns, msg = syncNamespaces("", []string{"app", "kube-system", ""}, false)
	if msg != "" || len(ns) != 1 || ns[0] != "app" {
		t.Fatalf("skip system: %#v %s", ns, msg)
	}
	ns, msg = syncNamespaces("kube-system", nil, true)
	if msg != "" || len(ns) != 1 || ns[0] != "kube-system" {
		t.Fatalf("explicit: %#v %s", ns, msg)
	}
	_, msg = syncNamespaces("secret", []string{"app"}, false)
	if msg == "" {
		t.Fatal("expected forbidden")
	}
}
