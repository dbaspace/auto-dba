import React, { useState } from 'react'
import { Alert, Button, Checkbox, Input, Modal, Radio, Space, Table, Tag } from 'antd'
import { isSensitiveConfigKey } from './cdc'
import { parseConfig, previewConfig, type Change, type ConfigRow, type Format } from './cdcConfigImport'

const colors = { 新增: 'green', 覆盖: 'orange', 无变化: 'default', 跳过: 'default' }

function display(value: string | undefined, row: Change) {
  if (value === undefined) return '—'
  if (isSensitiveConfigKey(row.key)) return '********'
  return <code style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{value || '（空字符串）'}</code>
}

export default function CdcConfigImportModal({ rows, onCancel, onMerge }: {
  rows: ConfigRow[]
  onCancel: () => void
  onMerge: (changes: Change[]) => void
}) {
  const [format, setFormat] = useState<Format>('auto')
  const [text, setText] = useState('')
  const [overwrite, setOverwrite] = useState(true)
  const [changes, setChanges] = useState<Change[]>()
  const [error, setError] = useState('')
  const updates = changes?.filter(c => c.action === '新增' || c.action === '覆盖') || []

  function preview() {
    try {
      setChanges(previewConfig(rows, parseConfig(text, format), overwrite))
      setError('')
    } catch (e) {
      setError((e as Error).message)
    }
  }

  return (
    <Modal open width={820} title="批量添加 Debezium 配置" onCancel={onCancel} maskClosable={false}
      footer={<Space>
        <Button onClick={onCancel}>取消</Button>
        {changes && <Button onClick={() => setChanges(undefined)}>返回修改</Button>}
        {changes
          ? <Button type="primary" disabled={!updates.length} onClick={() => onMerge(changes)}>确认合并（{updates.length}）</Button>
          : <Button type="primary" disabled={!text.trim()} onClick={preview}>解析并预览</Button>}
      </Space>}
    >
      {changes ? (
        <Space direction="vertical" style={{ width: '100%' }} size="middle">
          <div>
            {Object.entries(colors).map(([action, color]) => (
              <Tag key={action} color={color}>{action} {changes.filter(c => c.action === action).length}</Tag>
            ))}
          </div>
          <Table<Change> rowKey="key" size="small" tableLayout="fixed" pagination={false} scroll={{ y: 360, x: 650 }}
            dataSource={changes}
            columns={[
              { title: '操作', width: 90, render: (_, row) => <Tag color={colors[row.action]}>{row.action}</Tag> },
              { title: 'Key', dataIndex: 'key', render: key => <code style={{ overflowWrap: 'anywhere' }}>{key}</code> },
              { title: '当前值', dataIndex: 'previous', render: display },
              { title: '导入值', dataIndex: 'value', render: display },
            ]}
          />
          {updates.some(c => !c.value) && <Alert type="warning" showIcon message="部分配置将设为空字符串，配置项仍会保留。" />}
          <Alert type="info" showIcon message={updates.length
            ? '合并只更新当前编辑内容，点击页面上的「保存」后才会下发配置。'
            : '没有需要合并的变更。'} />
        </Space>
      ) : (
        <Space direction="vertical" style={{ width: '100%' }} size="middle">
          <Radio.Group value={format} onChange={e => { setFormat(e.target.value); setError('') }}
            options={[{ label: '自动识别', value: 'auto' }, { label: 'Key=Value', value: 'kv' }, { label: 'JSON', value: 'json' }]} />
          <Input.TextArea autoFocus aria-label="批量配置内容" rows={10} spellCheck={false}
            style={{ fontFamily: 'monospace' }} value={text}
            placeholder={'每行一组 Key=Value，也可粘贴 JSON 对象或片段\n\ntransforms.unwrap.delete.handling.mode=drop\ntransforms.unwrap.drop.tombstones=true\ntombstones.on.delete=false'}
            onChange={e => { setText(e.target.value); setError('') }} />
          <Checkbox checked={overwrite} onChange={e => setOverwrite(e.target.checked)}>覆盖已存在的 Key</Checkbox>
          <div>未导入的配置保持不变。已有敏感项的空值和脱敏占位符会自动跳过。</div>
          {error && <Alert type="error" showIcon message={error} />}
        </Space>
      )}
    </Modal>
  )
}
