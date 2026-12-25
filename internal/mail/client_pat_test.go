package mail

import (
	"errors"
	"net"
	"net/smtp"
	"strings"
	"testing"
)

// 仅回放 SMTP 响应，不使用监听端口、网络或真实邮件。
type clientSMTPReplies struct {
	net.Conn
	reply *strings.Reader
	sent  strings.Builder
}

func (c *clientSMTPReplies) Read(p []byte) (int, error)  { return c.reply.Read(p) }
func (c *clientSMTPReplies) Write(p []byte) (int, error) { return c.sent.Write(p) }
func (c *clientSMTPReplies) Close() error                { return nil }

func TestClientApplySMTP(t *testing.T) {
	for _, tc := range []struct{ reply, want string }{
		{"250 accepted\r\n", "sent"}, {"550 refused\r\n", "failed"}, {"", "unknown"},
	} {
		conn := &clientSMTPReplies{reply: strings.NewReader("220 hello\r\n250 ok\r\n250 ok\r\n250 ok\r\n354 input\r\n" + tc.reply)}
		client, err := smtp.NewClient(conn, "test.invalid")
		if err != nil {
			t.Fatal(err)
		}
		if negotiateTLS(client, "test.invalid", true) == nil || strings.Contains(conn.sent.String(), "MAIL FROM") {
			t.Fatal("plaintext SMTP allowed")
		}
		if err := negotiateTLS(client, "test.invalid", false); err != nil {
			t.Fatal("ordinary SMTP changed", err)
		}
		// 单独验证 DATA 阶段判定。模拟受理后连接立即关闭，不能再因 QUIT 错误而重发。
		err = deliverSMTP(client, nil, "from@test.invalid", []string{"to@test.invalid"}, []byte("mock body"), true)
		state := "sent"
		if errors.Is(err, ErrAcceptanceUnknown) {
			state = "unknown"
		} else if err != nil {
			state = "failed"
		}
		if state != tc.want || strings.Count(conn.sent.String(), "RCPT TO") != 1 || strings.Contains(conn.sent.String(), "QUIT") {
			t.Fatal(state, err)
		}
	}
}
