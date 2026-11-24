package handler

import (
	"testing"

	"auto-dba/internal/store"
)

func TestAcquirePATQuery(t *testing.T) {
	user := "pat-user-quota"
	inst := "pat-inst-quota"
	releaseAll := func(fns []func()) {
		for _, fn := range fns {
			fn()
		}
	}
	var held []func()
	for i := 0; i < store.DefaultPATQueryConcurrency; i++ {
		rel, ok := acquirePATQuery(user, inst, 0)
		if !ok {
			t.Fatalf("default slot %d", i)
		}
		held = append(held, rel)
	}
	if _, ok := acquirePATQuery(user, inst, 0); ok {
		t.Fatal("third default query should be rejected")
	}
	releaseAll(held)
	held = nil
	if _, ok := acquirePATQuery(user, inst, 0); !ok {
		t.Fatal("released slot should be usable again")
	}
	releasePATQuery(user, inst)

	for i := 0; i < 4; i++ {
		rel, ok := acquirePATQuery(user, inst, 4)
		if !ok {
			t.Fatalf("custom quota 4 rejected at %d", i)
		}
		held = append(held, rel)
	}
	if _, ok := acquirePATQuery(user, inst, 4); ok {
		t.Fatal("fifth query over custom quota 4")
	}
	releaseAll(held)

	var raised []func()
	for i := 0; i < store.DefaultPATInstanceInflight+2; i++ {
		rel, ok := acquirePATQuery(user, inst+"-high", store.DefaultPATInstanceInflight+2)
		if !ok {
			t.Fatalf("raised quota should pass the instance default, stopped at %d", i)
		}
		raised = append(raised, rel)
	}
	releaseAll(raised)
}
