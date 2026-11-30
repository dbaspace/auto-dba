package cdc

import (
	"context"
	"fmt"
	"strings"

	"auto-dba/internal/store"
)

// applyConfigPatch 只改父任务各 Connector 上的指定 key，不重建槽、publication 或初始化链路。
func (o *Orchestrator) applyConfigPatch(ctx context.Context, t *store.CDCTask) error {
	if t == nil {
		return fmt.Errorf("任务不存在")
	}
	parentID := strings.TrimSpace(t.ParentID)
	if parentID == "" {
		return fmt.Errorf("配置变更没有关联初始化任务")
	}
	parent, err := o.Store.GetCDC(parentID)
	if err != nil {
		return err
	}
	if parent == nil {
		return fmt.Errorf("父任务不存在")
	}
	op, items, err := ParseBatchConfigPatch(t.Description)
	if err != nil {
		_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
		return err
	}
	extra := parseTaskExtra(parent.Description)
	names := o.taskConnectorNames(parent, extra)
	if len(names) == 0 {
		_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
		return fmt.Errorf("没有 Connector")
	}
	primary := strings.TrimSpace(extra["connector_name"])
	var primaryBefore map[string]string
	var changedNames []string
	operator := strings.TrimSpace(parseTaskExtra(t.Description)["created_by"])
	for _, name := range names {
		cfg, cerr := o.ConnectorConfig(ctx, extra, name)
		if cerr != nil {
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return fmt.Errorf("读取 %s 配置失败: %w", name, cerr)
		}
		if len(cfg) == 0 {
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return fmt.Errorf("Connector %s 在 Connect 上不存在", name)
		}
		next, changed := PatchConnectorConfig(cfg, op, items)
		if name == primary || primaryBefore == nil {
			primaryBefore = cfg
		}
		if !changed {
			continue
		}
		if verr := ValidateAndNormalizeConnectorCfg(next); verr != nil {
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return fmt.Errorf("%s: %w", name, verr)
		}
		if perr := o.PutConnectorConfig(ctx, extra, name, next); perr != nil {
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return fmt.Errorf("更新 %s 失败: %w", name, perr)
		}
		changedNames = append(changedNames, name)
	}
	if len(changedNames) == 0 {
		o.appendLog(parent, "INFO", "debezium", "批量配置已是目标值，跳过 "+t.Name)
		_ = o.Store.UpdateCDCStatus(t.ID, store.StatusSucceeded, t.ApprovalStatus)
		return nil
	}
	if primaryBefore != nil {
		if _, verr := SaveConnectorConfigVersionIfChanged(o.Store, parent.ID, primaryBefore, VersionSourceBatchConfig, operator, ""); verr != nil {
			o.appendLog(parent, "WARN", "debezium", "写入配置版本失败："+verr.Error())
		}
	}
	storedNext, storedChanged := PatchConnectorConfig(CurrentConfigFromExtra(extra), op, items)
	if storedChanged {
		if werr := WriteTaskDebeziumConfig(o.Store, parent, storedNext); werr != nil {
			_ = o.Store.UpdateCDCStatus(t.ID, store.StatusFailed, t.ApprovalStatus)
			return werr
		}
	}
	if parent.Status == store.StatusPaused {
		o.appendLog(parent, "INFO", "debezium", "批量配置已保存。任务已暂停，恢复或手动重启后生效")
	} else if rerr := o.RestartConnectorTasks(ctx, parent, extra, changedNames); rerr != nil {
		o.appendLog(parent, "WARN", "debezium", "批量配置已保存，重启未完成："+rerr.Error())
	} else {
		o.appendLog(parent, "INFO", "debezium", "批量配置已保存并重启："+strings.Join(changedNames, ","))
	}
	_ = o.Store.UpdateCDCStatus(t.ID, store.StatusSucceeded, t.ApprovalStatus)
	return nil
}
