package cdc

import (
	"testing"
	"time"
)

func TestApplyInBackgroundDedupeAndDone(t *testing.T) {
	o := &Orchestrator{}
	done := make(chan error, 1)
	cdcBackgroundApply.Store("bg-hold", struct{}{})
	if o.ApplyInBackground("bg-hold", time.Second, nil) {
		t.Fatal("running task should not start again")
	}
	cdcBackgroundApply.Delete("bg-hold")

	if !o.ApplyInBackground("bg-1", time.Second, func(err error) { done <- err }) {
		t.Fatal("first start should run")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("apply without store should fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("done not called")
	}
	deadline := time.Now().Add(time.Second)
	for o.ApplyingInBackground("bg-1") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if o.ApplyingInBackground("bg-1") {
		t.Fatal("task should be released after finish")
	}
	if o.ApplyInBackground("", time.Second, nil) {
		t.Fatal("empty id should not start")
	}
}
