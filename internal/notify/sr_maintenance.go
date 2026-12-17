package notify

import (
	"auto-dba/internal/store"
	"fmt"
	"time"
)

func SrMaintenance(db *store.DB, secret string, m store.SrMaintenance, event string) {
	it, err := db.GetIssue(m.IssueID)
	if err != nil || it == nil {
		return
	}
	cfg, err := db.GetNotifyConfig()
	if err != nil || cfg == nil {
		return
	}
	smtp, _ := db.GetSMTPConfig(secret)
	link := ticketLink(smtp, it.ID)
	title := "StarRocks FE " + event
	body := fmt.Sprintf("%s\n节点 %s，申请人 %s，预计结束 %s\n工单 %s %s", title, m.Host, m.Operator, time.Unix(m.ExpectedEndAt, 0).Format(time.RFC3339), it.TicketNo, link)
	users := []string{m.Operator}
	if it.AssignedTo != "" && it.AssignedTo != m.Operator {
		users = append(users, it.AssignedTo)
	}
	if cfg.EmailOnTicketCreate {
		deliverApproverEmail(db, secret, it, users, title, body, body, "", &notifyAuditCtx{issue: it, statement: body})
	}
	if cfg.LarkOnTicketCreate {
		sendTicketLark(db, it, users, title, body, body, "")
	}
	sendApproverChannels(db, cfg, users, title, body, link, it.TicketNo, true)
}
