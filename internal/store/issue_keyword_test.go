package store

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"

	"auto-dba/internal/config"
)

func TestListIssuesKeywordMatchesSQLContent(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("AUTO_DBA_TEST_DSN"))
	if dsn == "" {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			t.Skip("no test dsn")
		}
		cfg, err := config.Load(filepath.Join(filepath.Dir(file), "..", "..", "config", "config.yaml"))
		if err != nil || cfg == nil {
			t.Skip("no test dsn")
		}
		dsn = strings.TrimSpace(cfg.DB.DSN)
	}
	if dsn == "" {
		t.Skip("no test dsn")
	}
	d, err := Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	suf := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	frag := "SqlFrag_" + suf
	hit := &Issue{
		TenantID:    DefaultTenantID,
		IssueType:   IssueTypeDML,
		TicketNo:    "TKH" + suf,
		DBName:      "other_db_" + suf,
		Description: "申请原因不含片段",
		SQLContent:  "DELETE FROM tbl_order WHERE note='" + frag + "'",
		Status:      StatusExecuted,
		Submitter:   "system",
	}
	miss := &Issue{
		TenantID:    DefaultTenantID,
		IssueType:   IssueTypeDML,
		TicketNo:    "TKM" + suf,
		DBName:      "db_order_master_" + suf,
		Description: "清理测试",
		SQLContent:  "SELECT 1",
		Status:      StatusExecuted,
		Submitter:   "system",
	}
	if err := d.CreateIssue(hit); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateIssue(miss); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM tbl_issues WHERE id IN (?,?)`, hit.ID, miss.ID)
	})

	bySQL, err := d.ListIssueSummariesInTenant(DefaultTenantID, IssueTypeDML, StatusExecuted, strings.ToLower(frag), "", true)
	if err != nil {
		t.Fatal(err)
	}
	if !issueHasTicket(bySQL, hit.TicketNo) || issueHasTicket(bySQL, miss.TicketNo) {
		t.Fatalf("sql keyword want %s only, got %v", hit.TicketNo, ticketNos(bySQL))
	}

	byDB, err := d.ListIssuesInTenant(DefaultTenantID, IssueTypeDML, StatusExecuted, miss.DBName, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if !issueHasTicket(byDB, miss.TicketNo) || issueHasTicket(byDB, hit.TicketNo) {
		t.Fatalf("db name keyword want %s only, got %v", miss.TicketNo, ticketNos(byDB))
	}
}

func issueHasTicket(list []Issue, no string) bool {
	for _, it := range list {
		if it.TicketNo == no {
			return true
		}
	}
	return false
}

func ticketNos(list []Issue) []string {
	out := make([]string, 0, len(list))
	for _, it := range list {
		if it.TicketNo != "" {
			out = append(out, it.TicketNo)
		}
	}
	return out
}
