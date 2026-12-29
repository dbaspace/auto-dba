package notify

import (
	"auto-dba/internal/store"
	"strings"
	"testing"
)

func TestHostLogDelivery(t *testing.T) {
	title, body := clientPATMessage("example", store.HostLogPrefix+"synthetic", "test")
	if !strings.Contains(title, "日志") || strings.Contains(body, "MCP") || strings.Contains(body, "X-Keeplus") || strings.Count(body, store.HostLogPrefix) != 1 {
		t.Fatal("wrong delivery template")
	}
}
