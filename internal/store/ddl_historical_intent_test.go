package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const intentSQL = "ALTER TABLE public.tbl_lxz_discount_account ADD COLUMN IF NOT EXISTS corporation_id bigint NOT NULL DEFAULT 0;"
const intentTrace = `{"success":true,"ended_at":"2026-10-27T06:11:12Z","success_count":1,"records":[{"instance_id":"inst","db":"db_report","sql":"` + intentSQL + `","status":"success"}]}`

func TestOfflineDDLLegacyIntentEvidence(t *testing.T) {
	const submitted = "2026-10-26T05:35:05Z"
	db := DDLRegistration{ID: "db", Instance: "inst", Name: "db_report", Owner: "B", InstanceOwner: "A", AuditID: "audit"}
	targets := []DDLRegistration{db}
	proof, why := legacyIntentProof(intentSQL, submitted, intentTrace, targets)
	if len(proof) != 64 || why != "" {
		t.Fatal(proof, why)
	}
	o := DDLOwnership{Targets: targets, Recipient: "B"}
	if o.TransferredTest("A", 0) || !o.TransferredTest("A", 1) {
		t.Fatal("version distinction")
	}
	o.LegacyProof = proof
	if !o.TransferredTest("A", 0) || o.TransferredTest("B", 0) {
		t.Fatal("wrong tenant")
	}
	second := db
	second.ID, second.Instance = "x", "inst2"
	multi := []DDLRegistration{db, second}
	record := strings.Split(intentTrace, "[")[1]
	trace := strings.Replace(intentTrace, record, strings.TrimSuffix(record, "]}")+","+strings.Replace(record, `"inst"`, `"inst2"`, 1), 1)
	trace = strings.Replace(trace, `"success_count":1`, `"success_count":2`, 1)
	if _, why := legacyIntentProof(intentSQL, submitted, trace, multi); why != "" {
		t.Fatal(why)
	}
	for _, tc := range []struct {
		name, raw, trace string
		targets          []DDLRegistration
	}{
		{"missing sql", "", intentTrace, targets},
		{"negative count", intentSQL, strings.Replace(intentTrace, `"success_count":1`, `"success_count":-1`, 1), targets},
		{"missing time", intentSQL, `{"success":true}`, targets},
		{"wrong time", intentSQL, strings.Replace(intentTrace, "10-27", "10-25", 1), targets},
		{"mismatch", intentSQL, strings.Replace(intentTrace, "DEFAULT 0", "DEFAULT 1", 1), targets},
		{"rolled back", intentSQL, strings.Replace(intentTrace, "{", `{"rolled_back":true,`, 1), targets},
		{"failed", intentSQL, strings.Replace(intentTrace, `"status":"success"`, `"status":"failed"`, 1), targets},
		{"compacted", intentSQL, strings.Replace(intentTrace, "{", `{"compacted":true,`, 1), targets},
		{"wrong db", intentSQL, strings.Replace(intentTrace, "db_report", "db_other", 1), targets},
		{"extra statement", intentSQL + " COMMENT ON TABLE x IS 'unnamed';", intentTrace, targets},
		{"partial", intentSQL, intentTrace, multi},
		{"no target", intentSQL, intentTrace, nil},
		{"no id", intentSQL, intentTrace, []DDLRegistration{{Name: db.Name, Instance: db.Instance}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if hash, msg := legacyIntentProof(tc.raw, submitted, tc.trace, tc.targets); hash != "" || msg == "" {
				t.Fatal(hash, msg)
			}
		})
	}
}

func TestOfflineDDLHistoricalIntentTransaction(t *testing.T) {
	for _, mode := range []string{"ok", "versioned", "restore", "suspend", "test-only", "denied", "impersonating", "recipient", "removed", "occupied", "correction", "moved", "version", "trace", "rebuilt", "revision", "tamper", "kind", "replace", "replay", "collision", "failure", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			m := &handlingRecorder{legacy: mode != "versioned"}
			conn := sql.OpenDB(m)
			defer conn.Close()
			d := &DB{db: conn, driver: "postgres"}
			src := ReleaseDDL{ID: "test", TenantID: "A"}
			if !m.legacy {
				src.CurrentVersionNo = 1
			}
			a := TicketReviewActor{UserID: "id", Username: "admin", TenantID: "A"}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			o, err := d.DDLCaseOwnership(ctx, src, nil)
			if err != nil || !o.TransferredTest("A", src.CurrentVersionNo) {
				t.Fatal(err, o)
			}
			v := &DDLHandling{Action: HistoricalIntent, Original: "A", Working: "A", ActorID: "id", RequestID: "request", Digest: "digest", Evidence: "evidence", Version: src.CurrentVersionNo, Ownership: o}
			e := DDLEvent{TenantID: "A", TestID: "test", Kind: "intent", Value: "已废弃", Reason: "历史测试无需生产发布", Actor: a.Username, Handling: v, Basis: "preview"}
			m.mode, m.denied, m.stale, m.committed = mode, mode == "denied", mode == "revision", false
			switch mode {
			case "restore":
				e.Previous, v.PreviousIntent, e.Value = "已废弃", "已废弃", ""
			case "suspend":
				e.Value = "暂缓"
			case "test-only":
				e.Value = "仅测试"
			case "tamper":
				v.Ownership.LegacyProof = "wrong"
			case "kind":
				e.Kind = "link"
			case "replace":
				e.Value = "已替代"
			case "recipient":
				a.TenantID, v.Working = "B", "B"
			case "impersonating":
				a.Impersonating = true
			case "collision":
				m.mode, v.Digest = "replay", "changed"
			case "failure":
				m.fail = "INSERT INTO tbl_ddl_release_events"
			case "cancel":
				cancel()
			}
			err = d.SaveDDLHandling(ctx, a, src, nil, "stamp", 0, e)
			success := slices.Contains([]string{"ok", "versioned", "restore", "suspend", "test-only", "replay"}, mode)
			if (err == nil) != success || m.committed != success || m.wroteIssue || (m.writes == 1) != (success && mode != "replay" || mode == "failure") {
				t.Fatal(err, m)
			}
			if !success {
				return
			}
			if !slices.Equal(m.tenants, []string{"publish/A", "publish/B"}) {
				t.Fatal(m.tenants)
			}
			if mode == "replay" {
				return
			}
			var saved DDLEvent
			if json.Unmarshal([]byte(m.event), &saved) != nil || saved.Kind != "intent" || saved.At == "" || saved.Previous != e.Previous || saved.Value != e.Value || saved.Reason != e.Reason || saved.Handling == nil || saved.Handling.Action != HistoricalIntent || saved.Handling.Working != "A" || saved.Handling.Ownership.Recipient != "B" || saved.Handling.ActorID != "id" {
				t.Fatal(m.event)
			}
		})
	}
}

func TestOfflineDDLOrdinaryIntentTransferRace(t *testing.T) {
	for _, mode := range []string{"normal", "moved", "removed", "forged"} {
		m := &handlingRecorder{}
		m.mode = mode
		conn := sql.OpenDB(m)
		d := &DB{db: conn, driver: "postgres"}
		e := DDLEvent{TestID: "test", TenantID: "A", Kind: "intent", Value: "已替代", Reason: "普通同租户意图"}
		if mode == "forged" {
			e.Handling = &DDLHandling{Action: HistoricalIntent}
		}
		err := d.SaveDDLEvent(e)
		conn.Close()
		if (err == nil) != (mode == "normal") || m.committed != (mode == "normal") || (m.writes == 1) != (mode == "normal") {
			t.Fatal(mode, err, m)
		}
	}
}
