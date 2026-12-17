import React from 'react'
import { Alert, Card, Table, Tag } from 'antd'

const stages: Record<string, string> = {
  PRECHECK: '执行前检查',
  PAUSE: '暂停消费',
  ADD_COLUMN: '目标表加列',
  WAIT_SCHEMA: '等待加列完成',
  ALTER_RL: '更新列映射',
  VERIFY: '校验映射和位点',
  RESUME: '恢复消费',
  CHECK_PROGRESS: '检查消费进度',
  SKIP: '映射已覆盖',
  SUCCESS: '完成',
  FAILED: '执行失败',
}
type RecordInfo = {
  ID: string
  Original: string
  Stage: string
  Before: string
  After: string
  Progress: string
  Verified: string
  Current: string
  PausedAt: string
  Owned: boolean
}
function records(raw: string) {
  try {
    return Object.entries(JSON.parse(raw) as Record<string, RecordInfo>).map(([name, value]) => ({ ...value, name }))
  } catch {
    return []
  }
}

export default function AlterProgress({ extra, failed }: { extra: Record<string, any>; failed: boolean }) {
  const jobs = records(extra.alter_rl_records)
  if (!jobs.length) return null
  const complete = jobs.filter((j) => ['SUCCESS', 'SKIP'].includes(j.Stage)).length
  const status = failed && complete && complete < jobs.length ? '部分完成' : stages[extra.alter_stage] || '执行中'
  const paused = jobs.filter((j) => j.Owned && !j.Current && j.Stage !== 'SUCCESS')
  return (
    <Card size="small" className="mb" title={'Routine Load 加列 · ' + status + ' · ' + complete + '/' + jobs.length}>
      {paused.length > 0 && (
        <Alert
          type="warning"
          showIcon
          message="存在尚未确认恢复的作业，请核对暂停时长、消费积压和 Kafka 保留期限"
          description={paused.map((j) => j.name + ' 自 ' + new Date(j.PausedAt).toLocaleString()).join('、')}
        />
      )}
      {failed && <Alert type="info" message="核实异常后点击重试，系统会重新核对作业和位点，跳过已完成的映射。" />}
      <Table
        size="small"
        rowKey="name"
        dataSource={jobs}
        pagination={false}
        scroll={{ x: 720 }}
        columns={[
          { title: '作业', dataIndex: 'name' },
          { title: '原状态', dataIndex: 'Original' },
          {
            title: '处理进度',
            render: (_, row) => {
              const bad = row.Stage.startsWith('FAILED_')
              return (
                <Tag color={bad ? 'red' : row.Stage === 'SUCCESS' ? 'green' : 'default'}>
                  {stages[row.Stage.replace(/^FAILED_/, '')] || row.Stage}
                  {bad ? '失败' : ''}
                </Tag>
              )
            },
          },
          {
            title: '位点校验',
            render: (_, r) => (r.Verified ? '暂停位点一致' : r.Stage === 'SKIP' ? '无需修改' : '待确认'),
          },
          {
            title: '恢复结果',
            render: (_, r) =>
              r.Current ? '运行中' : r.Stage === 'SKIP' ? '未改动' : r.Stage === 'SUCCESS' ? '保持暂停' : '待确认',
          },
        ]}
        expandable={{
          expandedRowRender: (r) => (
            <div>
              <div>作业 ID　{r.ID}</div>
              {[
                ['暂停位点', r.Progress],
                ['修改后位点', r.Verified],
                ['恢复后位点', r.Current],
                ['原列映射', r.Before],
                ['计划列映射', r.After],
              ].map(([label, value]) => (
                <details key={label}>
                  <summary>{label}</summary>
                  <pre style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', maxHeight: 260, overflow: 'auto' }}>
                    {value || '暂无记录'}
                  </pre>
                </details>
              ))}
            </div>
          ),
        }}
      />
      <div className="muted">请复核源表加列至暂停期间的新增字段值。消费位点一致无法证明此前的历史数据完整。</div>
    </Card>
  )
}
