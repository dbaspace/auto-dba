package notify

import (
	"fmt"
	"time"

	"auto-dba/internal/store"
)

func SrMaintenance(db *store.DB, secret string, m store.SrMaintenance, event string) {
	srEvent(db, secret, m.IssueID, "StarRocks FE "+event, fmt.Sprintf("节点 %s，申请人 %s，预计结束 %s", m.Host, m.Operator, time.Unix(m.ExpectedEndAt, 0).Format(time.RFC3339)))
}

func SrTwoVoters(db *store.DB, secret, issueID, name string) {
	srEvent(db, secret, issueID, "StarRocks 高可用降级", name+" 已执行 3 → 2 缩容，两个投票 FE 必须同时在线，请核对成员并尽快扩容。")
}

func srEvent(db *store.DB, secret, issueID, title, detail string) {
	it, err := db.GetIssue(issueID)
	if err != nil || it == nil {
		return
	}
	cfg, err := db.GetNotifyConfig()
	if err != nil || cfg == nil {
		return
	}
	smtp, _ := db.GetSMTPConfig(secret)
	link := ticketLink(smtp, it.ID)
	body := fmt.Sprintf("%s\n%s\n工单 %s %s", title, detail, it.TicketNo, link)
	users := []string{it.Submitter}
	if it.AssignedTo != "" && it.AssignedTo != it.Submitter {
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
