import { Select } from 'antd'
import type { FlowStage } from '../../utils/approvalFlow'
import './ApprovalFlowFields.css'

export default function ApprovalFlowFields({
  stages,
  assignees,
  loading,
  disabled,
  note,
  onChange,
  readOnlySingle,
}: {
  stages: FlowStage[]
  templateName?: string
  assignees: string[]
  loading?: boolean
  disabled?: boolean
  readOnlySingle?: boolean
  note?: string
  onChange: (index: number, value: string) => void
}) {
  if (!stages.length) return null
  return (
    <div className="approval-flow">
      {note ? <div className="approval-flow-note">{note}</div> : null}
      {stages.map((stage, index) => (
        <div className="approval-flow-step" key={`${stage.title}-${index}`}>
          <div className="approval-flow-rail">
            <span className={`approval-flow-dot${assignees[index] ? ' is-set' : ''}`} />
            {index < stages.length - 1 ? <span className="approval-flow-line" /> : null}
          </div>
          <div className="approval-flow-body">
            <div className="approval-flow-title">{stage.title}</div>
            {readOnlySingle && stage.approvers.length === 1 ? <span>{stage.approvers[0]}</span> : <Select
              showSearch
              allowClear
              disabled={disabled || !stage.approvers.length}
              loading={loading}
              placeholder={stage.approvers.length ? `选择${stage.title}` : '这一级没有可选审核人'}
              style={{ width: '100%' }}
              optionFilterProp="label"
              value={assignees[index] || undefined}
              onChange={(value) => onChange(index, value || '')}
              options={stage.approvers.map((name) => ({ value: name, label: name }))}
            />}
          </div>
        </div>
      ))}
    </div>
  )
}
