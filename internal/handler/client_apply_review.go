package handler

import (
	"errors"
	"log"

	"auto-dba/internal/store"
)

const reviewReadMessage = "审核配置读取失败，请稍后重试"

// 只统计当前节点的排除原因。不得把候选名单、节点标题或底层查询错误带到日志和响应中。
type reviewerFailure struct {
	source, templateID                       string
	stage, total                             int
	missing, disabled, locked, self, invalid int
	readFailed                               bool
}

// 附加主机日志授权直接使用此错误，保留原有文案。
func (f *reviewerFailure) Error() string {
	if f.readFailed {
		return reviewReadMessage
	}
	return clientTemplateError.Error()
}

func (f *reviewerFailure) eligible(applicant, reviewer *store.User) bool {
	if reviewer == nil {
		f.missing++
		return false
	}
	switch reviewer.ComputeStatus() {
	case store.UserStatusDisabled:
		f.disabled++
	case store.UserStatusLocked:
		f.locked++
	default:
		if store.ValidClientReviewer(applicant.ID, applicant.Username, reviewer.ID, reviewer.Username, true) {
			return true
		}
		if reviewer.ID != "" && reviewer.Username != "" && applicant.ID == reviewer.ID && applicant.Username == reviewer.Username {
			f.self++
		} else {
			f.invalid++
		}
	}
	return false
}

// 预览、提交和创建时复用同一组安全提示。日志申请维持旧的错误契约。
func (o *clientApplyOptions) reviewError(tenant string, err error, logOnly bool) error {
	var stage *reviewerFailure
	var tmpl *store.ClientTemplateError
	var validation store.ClientApplyError
	if errors.As(err, &stage) {
		if logOnly {
			return stage
		}
		var message string
		switch {
		case stage.readFailed:
			o.BlockedCode, message = "review_read_failed", reviewReadMessage
		case stage.self > 0:
			o.BlockedCode, message = "review_self_only", "您不能审核自己的申请，请联系管理员在同一级补充其他审核人。"
		default:
			o.BlockedCode, message = "review_unavailable", "当前审核人员不可用，请联系管理员检查人员配置。"
		}
		log.Printf("client_apply_review tenant=%q source=%q template=%q reason=%s stage=%d total=%d self=%d missing=%d disabled=%d locked=%d invalid=%d",
			tenant, stage.source, stage.templateID, o.BlockedCode, stage.stage, stage.total, stage.self, stage.missing, stage.disabled, stage.locked, stage.invalid)
		return errors.New(message)
	}
	invalid := errors.As(err, &validation) || errors.Is(err, clientTemplateError)
	if logOnly {
		if invalid {
			return clientTemplateError
		}
		return errors.New(reviewReadMessage)
	}
	if errors.As(err, &tmpl) {
		log.Printf("client_apply_review tenant=%q source=%q template=%q reason=%s", tenant, tmpl.Source, tmpl.TemplateID, tmpl.Reason)
	}
	switch {
	case errors.Is(err, store.ClientGlobalMissing) && (tmpl == nil || tmpl.Source == "global"):
		o.BlockedCode = "review_not_configured"
		return errors.New("当前租户尚未配置可用的审核流程，请联系平台管理员。")
	case invalid:
		o.BlockedCode = "review_invalid"
		return errors.New("当前审核配置无效，请联系平台管理员检查模版绑定和审核级别。")
	default:
		o.BlockedCode = "review_read_failed"
		return errors.New(reviewReadMessage)
	}
}
