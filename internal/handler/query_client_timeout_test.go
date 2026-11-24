package handler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/store"
)

func TestExplainQueryErrTimeout(t *testing.T) {
	pgErr := errors.New("ERROR: canceling statement due to statement timeout (SQLSTATE 57014)")
	if got := explainQueryErr(pgErr, 5*time.Second); got != "查询超过 5 秒已中断" {
		t.Fatalf("default db: %s", got)
	}
	if got := explainQueryErr(pgErr, 30*time.Second); got != "查询超过 30 秒已中断" {
		t.Fatalf("30s db: %s", got)
	}
	if got := explainQueryErr(context.DeadlineExceeded, 120*time.Second); got != "查询超过 120 秒已中断" {
		t.Fatalf("cap: %s", got)
	}
	if got := explainQueryErr(pgErr, (&store.Database{}).EffectiveQueryTimeout()); got != "查询超过 5 秒已中断" {
		t.Fatalf("unset db: %s", got)
	}
	if got := explainQueryErr(pgErr, (&store.Database{QueryTimeoutSec: 30}).EffectiveQueryTimeout()); got != "查询超过 30 秒已中断" {
		t.Fatalf("set db: %s", got)
	}
}

func TestExplainQueryErrBoolean(t *testing.T) {
	got := explainQueryErr(errors.New("ERROR: operator does not exist: boolean = integer (SQLSTATE 42883)"), 5*time.Second)
	if !strings.Contains(got, "boolean = integer") || !strings.Contains(got, "true 或 false") {
		t.Fatalf("got: %s", got)
	}
}

func TestExplainQueryErrOther(t *testing.T) {
	raw := "relation does not exist"
	if got := explainQueryErr(errors.New(raw), 5*time.Second); got != raw {
		t.Fatalf("got: %s", got)
	}
}

func TestNormalizeClientRequestID(t *testing.T) {
	if normalizeClientRequestID("abc") != "" {
		t.Fatal("short")
	}
	if normalizeClientRequestID("not valid!") != "" {
		t.Fatal("symbol")
	}
	id := "6f88d772-3247-4ffe-ac3b-f9afebbdfa62"
	if normalizeClientRequestID(id) != id {
		t.Fatal(id)
	}
}
