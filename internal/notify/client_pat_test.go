package notify

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/store"
)

func TestClientApplyVerifiedChannels(t *testing.T) {
	u := &store.User{ID: "applicant", Email: "editable@example.invalid", LarkID: "directory-id", LarkOpenID: "open-identifier", LarkEmail: "verified@example.invalid"}
	smtp := &store.SMTPConfig{Enabled: true, Host: "smtp.invalid", From: "robot@example.invalid"}
	lark := &larkSender{appID: "app"}
	cfg := &store.NotifyConfig{LarkOnTicketCreate: true, EmailOnTicketCreate: true}
	if len(personalRoutes(u, cfg, lark, smtp)) != 0 {
		t.Fatal("unverified profile")
	}
	u.LarkSyncTime = time.Now().UTC().Format(time.RFC3339)
	if len(personalRoutes(u, cfg, nil, smtp)) != 0 {
		t.Fatal("mobile-only directory match must not authorize email")
	}
	u.LarkEmailVerified = true
	routes := personalRoutes(u, cfg, lark, smtp)
	if len(routes) != 2 || routes[0].channel != "lark" || routes[1].channel != "email" || strings.Contains(routes[0].mask, u.LarkOpenID) || strings.Contains(routes[1].mask, u.LarkEmail) {
		t.Fatal("invalid channel preview")
	}
	if len(personalRoutes(u, cfg, nil, smtp)) != 1 || len(personalRoutes(u, cfg, lark, nil)) != 1 {
		t.Fatal("one channel should suffice")
	}
	u.Email = "replacement@example.invalid"
	if personalRoutes(u, cfg, lark, smtp)[1].digest != routes[1].digest {
		t.Fatal("editable address influenced delivery")
	}
	u.LarkEmail = "a@example.invalid, b@example.invalid"
	if len(personalRoutes(u, cfg, nil, smtp)) != 0 {
		t.Fatal("multiple recipients")
	}
	u.LoginDisabled = true
	if len(personalRoutes(u, cfg, lark, smtp)) != 0 {
		t.Fatal("blocked user")
	}
}

func TestClientApplyPATMessage(t *testing.T) {
	const expires = "2027-02-01T11:00:00Z"
	title, body := clientPATMessage("T1", "mock-secret", expires)
	if title != "客户端访问已开通 T1" || strings.Count(body, "mock-secret") != 1 {
		t.Fatal("unexpected title or number of credentials")
	}
	note, template, ok := strings.Cut(body, "\n\n{")
	if !ok || !strings.Contains(note, "个人访问令牌\nmock-secret\n") || !strings.Contains(note, expires) ||
		!strings.Contains(note, "客户端访问申请-T1") || !strings.Contains(note, "勿转发") ||
		!strings.Contains(note, "MCP 配置模板\nAuthorization 填写工单系统申请的令牌，保留 Bearer 前缀和空格。\nX-Keeplus-Token 填写上方签发的个人访问令牌。") {
		t.Fatal("missing token details, instructions or separate template")
	}
	var config struct {
		Servers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte("{"+template), &config); err != nil {
		t.Fatal("invalid MCP JSON", err)
	}
	server := config.Servers["common-cli"]
	want := map[string]string{
		"Authorization":      "Bearer <替换工单系统申请令牌>",
		"X-Ticket-Base-URL":  "https://oncall-ticket.restosuite.ai",
		"X-Keeplus-Token":    "<替换自己申请数据库令牌>",
		"X-Keeplus-Base-URL": "https://keeplus.restosuite.cn",
	}
	if len(config.Servers) != 1 || server.URL != "http://keeplus.restosuite.cn/mcp" || !maps.Equal(server.Headers, want) {
		t.Fatal("MCP template differs from the supplied URL, headers or placeholders")
	}
}

func TestClientApplyPersonalDelivery(t *testing.T) {
	wantTitle, wantBody := clientPATMessage("T1", "mock-secret", "2027-02-01T11:00:00Z")
	for _, tc := range []struct {
		first, second, want, calls string
		changed                    bool
	}{
		{"sent", "sent", "sent", "lark,email", false},
		{"sent", "failed", "sent", "lark,email", false},
		{"sent", "unknown", "sent", "lark,email", false},
		{"unknown", "sent", "sent", "lark,email", false},
		{"unknown", "failed", "unknown", "lark,email", false},
		{"failed", "unknown", "unknown", "lark,email", false},
		{"unknown", "unknown", "unknown", "lark,email", false},
		{"failed", "sent", "sent", "lark,email", false},
		{"failed", "failed", "failed", "lark,email", false},
		{"sent", "sender_panic", "sent", "lark,email", false},
		{"sender_panic", "sent", "sent", "lark,email", false},
		{"sender_panic", "failed", "unknown", "lark,email", false},
		{"failed", "sent", "failed", "lark", true},
		{"sent", "sent", "sent", "lark", true},
	} {
		var calls []string
		checks := 0
		resolve := func() []personalRoute {
			checks++
			email := "email-hash"
			if checks > 1 && tc.changed {
				email = "changed"
			}
			route := func(key, digest, status string) personalRoute {
				return personalRoute{channel: key, digest: digest, send: func(title, body string) string {
					if title != wantTitle || body != wantBody {
						t.Fatal("channel received a different message")
					}
					calls = append(calls, key)
					if status == "sender_panic" {
						panic(body)
					}
					return status
				}}
			}
			return []personalRoute{route("lark", "lark-hash", tc.first), route("email", email, tc.second)}
		}
		state, attempts := deliverPersonalToken(map[string]string{"lark": "lark-hash", "email": "email-hash"}, resolve, wantTitle, wantBody)
		emailCode := tc.second
		if tc.changed {
			emailCode = "recipient_or_token_inactive"
		}
		if checks != 2 || state != tc.want || strings.Join(calls, ",") != tc.calls ||
			len(attempts) != 2 || attempts[0].Channel != "lark" || attempts[0].Code != tc.first ||
			attempts[1].Channel != "email" || attempts[1].Code != emailCode {
			t.Fatalf("lark=%s email=%s changed=%v state=%s calls=%v", tc.first, tc.second, tc.changed, state, calls)
		}
		b, err := json.Marshal(attempts)
		if err != nil || strings.Contains(string(b), "mock-secret") || strings.Contains(string(b), "mcpServers") {
			t.Fatal("unsafe delivery record")
		}
	}
}

func TestClientApplyOriginalChannelsOnly(t *testing.T) {
	for _, channel := range []string{"lark", "email"} {
		var calls []string
		route := func(name string) personalRoute {
			return personalRoute{channel: name, digest: name + "-hash", send: func(_, _ string) string {
				calls = append(calls, name)
				return store.ClientDeliverySent
			}}
		}
		resolve := func() []personalRoute { return []personalRoute{route("lark"), route("email"), route(channel)} }
		original := map[string]string{channel: channel + "-hash"}
		state, attempts := deliverPersonalToken(original, resolve, "T1", "mock-secret")
		if state != store.ClientDeliverySent || len(attempts) != 1 || len(calls) != 1 || calls[0] != channel {
			t.Fatal("unexpected recipient or duplicate delivery", calls)
		}
		state, attempts = deliverPersonalToken(original, func() []personalRoute { return nil }, "T1", "mock-secret")
		if state != store.ClientDeliveryFailed || len(attempts) != 1 || attempts[0].Code != "recipient_or_token_inactive" {
			t.Fatal("unavailable recipient")
		}
	}
}

func TestClientApplyLarkReply(t *testing.T) {
	for _, tc := range []struct {
		http       int
		body, want string
	}{
		{200, `{"code":0}`, "sent"}, {200, `{"code":123}`, "failed"}, {200, `{}`, "unknown"},
		{503, `{"code":123}`, "unknown"}, {408, "", "unknown"}, {200, "garbage", "unknown"},
	} {
		if got := privateLarkResult(tc.http, strings.NewReader(tc.body)); got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
}
