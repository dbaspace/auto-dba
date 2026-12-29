package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	netmail "net/mail"
	"strings"
	"time"

	"auto-dba/internal/mail"
	"auto-dba/internal/store"
)

// 与普通工单通知隔离。收件地址只来自服务端已同步的个人档案，不使用机器人、群、IM 备注或自由编辑的邮箱。
type personalRoute struct {
	channel, mask, digest string
	send                  func(string, string) string
}

func personalRoutes(u *store.User, cfg *store.NotifyConfig, lark *larkSender, smtp *store.SMTPConfig) []personalRoute {
	if u == nil || u.ID == "" || u.IsLoginBlocked() || cfg == nil {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, u.LarkSyncTime); err != nil {
		return nil
	}
	id, kind := strings.TrimSpace(u.LarkOpenID), "open_id"
	if id == "" {
		id, kind = strings.TrimSpace(u.LarkID), "user_id"
	}
	var routes []personalRoute
	if id != "" && cfg.LarkOnTicketCreate && lark != nil && !strings.ContainsAny(id, " ,;\r\n\t") {
		mask := "***"
		if len(id) > 4 {
			mask += id[len(id)-4:]
		}
		routes = append(routes, personalRoute{"lark", "Lark 私聊 " + mask, store.ClientPreviewVersion(u.ID, "lark", lark.appID, kind, id),
			func(title, body string) string { return lark.sendPrivateToken(kind, id, title+"\n"+body) }})
	}
	address := strings.TrimSpace(u.LarkEmail)
	parsed, err := netmail.ParseAddress(address)
	if u.LarkEmailVerified && cfg.EmailOnTicketCreate && smtp.Ready() && err == nil && parsed.Address == address && !strings.ContainsAny(address+smtp.From+smtp.Username, "\r\n") {
		mc := mail.Config{Host: smtp.Host, Port: smtp.Port, Username: smtp.Username, Password: smtp.Password, From: smtp.From, UseTLS: smtp.UseTLS, AuthWay: smtp.AuthWay, Sensitive: true}
		routes = append(routes, personalRoute{"email", "邮件 ***" + address[strings.LastIndex(address, "@"):], store.ClientPreviewVersion(u.ID, "email", address),
			func(title, body string) string {
				err := mail.Send(mc, address, title, body, "")
				if err == nil {
					return store.ClientDeliverySent
				}
				if errors.Is(err, mail.ErrAcceptanceUnknown) {
					return store.ClientDeliveryUnknown
				}
				return store.ClientDeliveryFailed
			}})
	}
	return routes
}

func loadPersonalRoutes(db *store.DB, key string, u *store.User) []personalRoute {
	cfg, failed, err := db.LoadNotifyConfig()
	if err != nil || failed || cfg == nil {
		return nil
	}
	globalReg.mu.RLock()
	lark, _ := globalReg.lark.(*larkSender)
	globalReg.mu.RUnlock()
	var smtp *store.SMTPConfig
	if cfg.EmailOnTicketCreate {
		smtp, err = db.GetSMTPConfig(key)
		if err != nil {
			smtp = nil
		}
	}
	return personalRoutes(u, cfg, lark, smtp)
}

// ClientPATDestinations 返回只适用于本人的脱敏预览和内部指纹。终审时只允许原先确认过的渠道。
func ClientPATDestinations(db *store.DB, key string, u *store.User, original map[string]string) ([]string, map[string]string, error) {
	var labels []string
	hashes := map[string]string{}
	for _, r := range loadPersonalRoutes(db, key, u) {
		if original != nil && original[r.channel] != r.digest {
			continue
		}
		labels = append(labels, r.mask)
		hashes[r.channel] = r.digest
	}
	if len(labels) == 0 {
		if original != nil {
			return nil, nil, errors.New("申请时核实的个人通知渠道已变更或不可用，请撤销后重新申请")
		}
		return nil, nil, errors.New("无可用个人通知渠道，请联系管理员同步本人 Lark 身份或邮箱，并启用对应的工单通知")
	}
	return labels, hashes, nil
}

// 只向已核实的个人身份发送一次，不使用普通消息的候选轮询和自动重试。
func (s *larkSender) sendPrivateToken(kind, id, text string) string {
	token, err := s.accessToken()
	if err != nil {
		return store.ClientDeliveryFailed
	}
	payload, _ := json.Marshal(map[string]string{"receive_id": id, "msg_type": "text", "content": mustJSON(map[string]string{"text": text})})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/open-apis/im/v1/messages?receive_id_type="+kind, bytes.NewReader(payload))
	if err != nil {
		return store.ClientDeliveryFailed
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return store.ClientDeliveryUnknown
	}
	defer resp.Body.Close()
	return privateLarkResult(resp.StatusCode, resp.Body)
}

func privateLarkResult(status int, body io.Reader) string {
	var response struct {
		Code *int `json:"code"`
	}
	if status >= 500 || status == 408 || json.NewDecoder(io.LimitReader(body, 65536)).Decode(&response) != nil || response.Code == nil {
		return store.ClientDeliveryUnknown
	}
	if *response.Code != 0 {
		return store.ClientDeliveryFailed
	}
	if status >= 200 && status < 300 {
		return store.ClientDeliverySent
	}
	return store.ClientDeliveryUnknown
}

// 模板保持可独立复制，两个凭据均使用占位符。签发的令牌只出现在正文中一次。
const clientMCPTemplate = `{
  "mcpServers": {
    "common-cli": {
      "url": "http://keeplus.restosuite.cn/mcp",
      "headers": {
        "Authorization": "Bearer <替换工单系统申请令牌>",
        "X-Ticket-Base-URL": "https://oncall-ticket.restosuite.ai",
        "X-Keeplus-Token": "<替换自己申请数据库令牌>",
        "X-Keeplus-Base-URL": "https://keeplus.restosuite.cn"
      }
    }
  }
}`

func clientPATMessage(no, raw, expiresAt string) (title, body string) {
	if strings.HasPrefix(raw, store.HostLogPrefix) {
		return "主机日志只读授权 " + no, fmt.Sprintf("工单号　%s\n个人访问令牌\n%s\n到期时间　%s\n仅限获批主机日志查询，须另行绑定日志源。请勿转发或用于普通客户端查询。", no, raw, expiresAt)
	}
	title = "客户端访问已开通 " + no
	body = fmt.Sprintf(`工单号　%s
令牌名称　客户端访问申请-%s
个人访问令牌
%s
到期时间　%s
仅用于本人已有权限内的客户端查询。请妥善保存，勿转发。如有泄露，请到「我的访问令牌」吊销。

MCP 配置模板
Authorization 填写工单系统申请的令牌，保留 Bearer 前缀和空格。
X-Keeplus-Token 填写上方签发的个人访问令牌。

%s`, no, no, raw, expiresAt, clientMCPTemplate)
	return title, body
}

func sendPersonalToken(channel, digest string, resolve func() []personalRoute, title, body string) (code string) {
	defer func() {
		// 单个渠道异常不能覆盖另一渠道的受理结果，也不能记录可能含有令牌的异常内容。
		if recover() != nil {
			code = "sender_panic"
		}
	}()
	for _, r := range resolve() {
		if r.channel == channel && r.digest == digest {
			return r.send(title, body)
		}
	}
	return "recipient_or_token_inactive"
}

func deliverPersonalToken(original map[string]string, resolve func() []personalRoute, title, body string) (string, []store.ClientDeliveryAttempt) {
	// 每个已核实的渠道独立投递一次。任一受理即保留令牌，均未受理时才进入确认或吊销流程。
	state := store.ClientDeliveryFailed
	var attempts []store.ClientDeliveryAttempt
	for _, channel := range []string{"lark", "email"} {
		if original[channel] == "" {
			continue
		}
		code := sendPersonalToken(channel, original[channel], resolve, title, body)
		attempts = append(attempts, store.ClientDeliveryAttempt{Channel: channel, At: time.Now().UTC().Format(time.RFC3339), Code: code})
		switch code {
		case store.ClientDeliverySent:
			state = store.ClientDeliverySent
		case store.ClientDeliveryUnknown, "sender_panic":
			if state != store.ClientDeliverySent {
				state = store.ClientDeliveryUnknown
			}
		}
	}
	if len(attempts) == 0 {
		attempts = append(attempts, store.ClientDeliveryAttempt{At: time.Now().UTC().Format(time.RFC3339), Code: "recipient_or_token_inactive"})
	}
	return state, attempts
}

// 明文只在本进程短暂存在，不进入通用通知队列。限制同时对外投递的数量。
var clientDeliverySlots = make(chan struct{}, 8)

// DeliverClientPAT 只在终审提交后调用。进程退出或回写异常由超时任务处理，不持久化待发正文。
func DeliverClientPAT(db *store.DB, key, id, no, uid, username string, original map[string]string, result store.ClientApplyResult, raw string) {
	defer func() {
		if recover() != nil {
			// 不能输出导致异常的请求、响应或参数，未知状态留给回收任务。
			log.Printf("client PAT ticket=%s delivery=unknown code=sender_panic", no)
			recordClientDelivery(db, id, no, store.ClientDeliveryUnknown, []store.ClientDeliveryAttempt{{At: time.Now().UTC().Format(time.RFC3339), Code: "sender_panic"}})
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	select {
	case clientDeliverySlots <- struct{}{}:
		defer func() { <-clientDeliverySlots }()
	case <-ctx.Done():
		recordClientDelivery(db, id, no, store.ClientDeliveryFailed, []store.ClientDeliveryAttempt{{At: time.Now().UTC().Format(time.RFC3339), Code: "queue_timeout"}})
		return
	}
	resolve := func() []personalRoute {
		if ctx.Err() != nil || raw == "" {
			return nil
		}
		u, err := db.GetUserByID(uid)
		if err != nil || u == nil || u.Username != username || u.IsLoginBlocked() {
			return nil
		}
		routes := loadPersonalRoutes(db, key, u)
		gs, ps, err := db.ClientApplyStatus(ctx, uid, result)
		if err != nil || gs != "active" || ps != "active" || ctx.Err() != nil {
			return nil
		}
		return routes
	}
	title, body := clientPATMessage(no, raw, result.ExpiresAt)
	state, attempts := deliverPersonalToken(original, resolve, title, body)
	recordClientDelivery(db, id, no, state, attempts)
}

func recordClientDelivery(db *store.DB, id, no, state string, attempts []store.ClientDeliveryAttempt) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := 0; i < 3; i++ {
		if db.FinishClientDelivery(ctx, id, state, attempts) == nil {
			return
		}
		select {
		case <-ctx.Done():
			log.Printf("client PAT ticket=%s code=delivery_update_timeout", no)
			return
		case <-time.After(time.Second):
		}
	}
	log.Printf("client PAT ticket=%s code=delivery_update_failed", no)
}
