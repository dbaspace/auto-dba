package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const dqlApprovalSettingsID = "default"

// DQLApprovalSettings 数据导出的 DBA / 安全审批名单。一行两列，每列是登录名 JSON 数组。
type DQLApprovalSettings struct {
	DBAApprovers      []string
	SecurityApprovers []string
	UpdatedBy         string
	UpdatedAt         string
}

func (d *DB) ensureDQLApprovalSettingsTable() error {
	if d == nil || d.db == nil {
		return nil
	}
	_, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_dql_approval_settings (
		id TEXT PRIMARY KEY,
		dba_approvers TEXT NOT NULL DEFAULT '',
		security_approvers TEXT NOT NULL DEFAULT '',
		updated_by TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL
	)`)
	return err
}

func (d *DB) GetDQLApprovalSettings() (*DQLApprovalSettings, error) {
	if d == nil || d.db == nil {
		return &DQLApprovalSettings{}, nil
	}
	var dbaRaw, secRaw, updatedBy, updatedAt string
	err := d.QueryRow(
		`SELECT dba_approvers, security_approvers, updated_by, updated_at FROM tbl_dql_approval_settings WHERE id=?`,
		dqlApprovalSettingsID,
	).Scan(&dbaRaw, &secRaw, &updatedBy, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return &DQLApprovalSettings{}, nil
	}
	if err != nil {
		return nil, err
	}
	return &DQLApprovalSettings{
		DBAApprovers:      parseDQLApproverNames(dbaRaw),
		SecurityApprovers: parseDQLApproverNames(secRaw),
		UpdatedBy:         strings.TrimSpace(updatedBy),
		UpdatedAt:         strings.TrimSpace(updatedAt),
	}, nil
}

func (d *DB) SaveDQLApprovalSettings(dba, sec []string, updatedBy string) (*DQLApprovalSettings, error) {
	if d == nil || d.db == nil {
		return nil, errors.New("存储不可用")
	}
	dba = normalizeDQLApproverNames(dba)
	sec = normalizeDQLApproverNames(sec)
	if err := d.requireActiveUsernames(append(append([]string{}, dba...), sec...)); err != nil {
		return nil, err
	}
	dbaJSON, err := json.Marshal(dba)
	if err != nil {
		return nil, err
	}
	secJSON, err := json.Marshal(sec)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	updatedBy = strings.TrimSpace(updatedBy)
	_, err = d.Exec(`
INSERT INTO tbl_dql_approval_settings(id, dba_approvers, security_approvers, updated_by, updated_at)
VALUES(?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  dba_approvers=EXCLUDED.dba_approvers,
  security_approvers=EXCLUDED.security_approvers,
  updated_by=EXCLUDED.updated_by,
  updated_at=EXCLUDED.updated_at`,
		dqlApprovalSettingsID, string(dbaJSON), string(secJSON), updatedBy, now)
	if err != nil {
		return nil, err
	}
	return &DQLApprovalSettings{
		DBAApprovers: dba, SecurityApprovers: sec, UpdatedBy: updatedBy, UpdatedAt: now,
	}, nil
}

func (d *DB) requireActiveUsernames(names []string) error {
	seen := map[string]struct{}{}
	for _, name := range names {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		u, err := d.GetUserByUsername(name)
		if err != nil {
			return err
		}
		if u == nil || u.IsLoginBlocked() {
			return errors.New("审批人须为未禁止登录的用户：" + strings.TrimSpace(name))
		}
	}
	return nil
}

// ActiveDQLApproverNames 去掉不存在或已禁止登录的账号。
func (d *DB) ActiveDQLApproverNames() (dba, sec []string, err error) {
	s, err := d.GetDQLApprovalSettings()
	if err != nil || s == nil {
		return nil, nil, err
	}
	dba, err = d.filterActiveUsernames(s.DBAApprovers)
	if err != nil {
		return nil, nil, err
	}
	sec, err = d.filterActiveUsernames(s.SecurityApprovers)
	if err != nil {
		return nil, nil, err
	}
	return dba, sec, nil
}

func (d *DB) filterActiveUsernames(names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, name := range names {
		u, err := d.GetUserByUsername(name)
		if err != nil {
			return nil, err
		}
		if u == nil || u.IsLoginBlocked() {
			continue
		}
		out = append(out, u.Username)
	}
	return out, nil
}

// UserCanReviewDQLPhase 当前用户是否能审批这张导出单的 DBA 关或安全关。不看租户成员。
func (d *DB) UserCanReviewDQLPhase(it *Issue, username string) bool {
	if d == nil {
		return false
	}
	dba, sec, err := d.ActiveDQLApproverNames()
	if err != nil {
		return false
	}
	return UserCanReviewDQLWith(it, username, dba, sec)
}

// UserCanReviewDQLWith 用已经取到的审批人名单判断，避免列表里每张单再查一次。
func UserCanReviewDQLWith(it *Issue, username string, dba, sec []string) bool {
	if it == nil || it.IssueType != IssueTypeDQL || it.Status != StatusPending {
		return false
	}
	phase := DQLReviewPhase(it.NeedRollback, it.AssignedTo, it.Status)
	if phase != "dba" && phase != "security" {
		return false
	}
	return UserOnDQLReviewList(phase, username, dba, sec)
}

// DQLReviewPhase 导出单当前审批关。指定人员关返回 assignee，未进入 DBA/安全关时不按名单放行。
func DQLReviewPhase(needRollback, assignedTo, status string) string {
	if status != StatusPending {
		return "done"
	}
	var doc struct {
		DBA   string `json:"dba_assigned_to"`
		Sec   string `json:"security_assigned_to"`
		Phase string `json:"dql_approval_phase"`
	}
	raw := strings.TrimSpace(needRollback)
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &doc)
	}
	dba := strings.TrimSpace(doc.DBA)
	sec := strings.TrimSpace(doc.Sec)
	if dba == "" || sec == "" {
		return "done"
	}
	switch strings.ToLower(strings.TrimSpace(doc.Phase)) {
	case "assignee":
		return "assignee"
	case "dba":
		return "dba"
	case "security":
		return "security"
	case "done":
		return "done"
	}
	at := strings.TrimSpace(assignedTo)
	switch {
	case strings.EqualFold(at, sec):
		return "security"
	case strings.EqualFold(at, dba):
		return "dba"
	default:
		return "assignee"
	}
}

// UserOnDQLReviewList phase 为 dba 或 security 时，用户名在对应名单里即可。
func UserOnDQLReviewList(phase, username string, dba, sec []string) bool {
	username = strings.TrimSpace(username)
	if username == "" {
		return false
	}
	var list []string
	switch phase {
	case "dba":
		list = dba
	case "security":
		list = sec
	default:
		return false
	}
	for _, name := range list {
		if strings.EqualFold(strings.TrimSpace(name), username) {
			return true
		}
	}
	return false
}

func parseDQLApproverNames(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}
	}
	if strings.HasPrefix(raw, "[") {
		var names []string
		if json.Unmarshal([]byte(raw), &names) == nil {
			return normalizeDQLApproverNames(names)
		}
	}
	return normalizeDQLApproverNames(ParseApproverWhitelist(raw))
}

func normalizeDQLApproverNames(names []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	return out
}
