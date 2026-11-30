import React, { useEffect, useMemo, useState } from 'react'
import { Alert, AutoComplete, Button, Checkbox, Input, Modal, Select, Space, message } from 'antd'
import api from '../../api/request'

interface TaskRef {
  id: string
  name: string
}

interface Item {
  key: string
  value: string
}

interface TaskView {
  id: string
  name: string
  message?: string
  current?: { connector: string; key: string; value: string }[]
}

interface Preview {
  approval_required?: boolean
  submit?: TaskView[]
  skipped?: TaskView[]
  failed?: TaskView[]
}

interface KeyTask {
  id: string
  name: string
  value: string
}

interface KeyRow {
  key: string
  tasks: KeyTask[]
}

const missingKey = '（无此 key）'

function keySummary(row: KeyRow): string {
  const present = (row.tasks || []).filter((t) => t.value !== missingKey)
  if (!present.length) return ''
  const same = present.every((t) => t.value === present[0].value)
  const count = `${present.length}/${row.tasks.length}`
  return same ? `${count} 当前值 ${present[0].value}` : `${count} 当前值不同`
}

export default function CdcDebeziumBatchModal({
  open,
  tasks,
  onClose,
  onSubmitted,
}: {
  open: boolean
  tasks: TaskRef[]
  onClose: () => void
  onSubmitted: () => void
}) {
  const [op, setOp] = useState<'set' | 'delete'>('set')
  const [items, setItems] = useState<Item[]>([{ key: '', value: '' }])
  const [deleteKeys, setDeleteKeys] = useState<string[]>([])
  const [keyRows, setKeyRows] = useState<KeyRow[]>([])
  const [keyFailed, setKeyFailed] = useState<TaskView[]>([])
  const [reviewer, setReviewer] = useState('')
  const [reviewers, setReviewers] = useState<string[]>([])
  const [preview, setPreview] = useState<Preview | null>(null)
  const [loading, setLoading] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const taskKey = tasks.map((t) => t.id).join(',')

  const keyOptions = useMemo(
    () =>
      keyRows.map((row) => ({
        value: row.key,
        label: (
          <div>
            <div>{row.key}</div>
            <div className="muted">{keySummary(row)}</div>
          </div>
        ),
      })),
    [keyRows],
  )

  useEffect(() => {
    if (!open) return
    setOp('set')
    setItems([{ key: '', value: '' }])
    setDeleteKeys([])
    setKeyRows([])
    setKeyFailed([])
    setPreview(null)
    setReviewer('')
    let cancelled = false
    api
      .get('/cdc-sync/reviewers')
      .then(({ data }) => {
        if (cancelled) return
        const names = (data?.data || []).map((s: any) => String(s || '').trim()).filter(Boolean)
        setReviewers(names)
        if (names.length === 1) setReviewer(names[0])
      })
      .catch(() => {
        if (!cancelled) setReviewers([])
      })
    api
      .post('/cdc-sync/tasks/debezium-config/batch/keys', { task_ids: tasks.map((t) => t.id) }, { silent: true })
      .then(({ data }) => {
        if (cancelled) return
        const rows = Array.isArray(data?.data?.keys) ? data.data.keys : []
        setKeyRows(rows)
        setKeyFailed(Array.isArray(data?.data?.failed) ? data.data.failed : [])
      })
      .catch((e: any) => {
        if (cancelled) return
        setKeyRows([])
        setKeyFailed([])
        message.error(e?.response?.data?.message || '读取可修改的 key 失败')
      })
    return () => {
      cancelled = true
    }
    // taskKey 覆盖所选任务变化；tasks 在同一次打开里由 taskKey 代表。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, taskKey])

  function payload() {
    const picked =
      op === 'delete'
        ? deleteKeys.map((key) => ({ key, value: '' }))
        : items.map((it) => ({ key: it.key.trim(), value: it.value })).filter((it) => it.key)
    return {
      task_ids: tasks.map((t) => t.id),
      op,
      items: picked,
      assigned_to: reviewer,
    }
  }

  async function runPreview() {
    const body = payload()
    if (!body.items.length) {
      message.warning(op === 'delete' ? '请选择要删除的 key' : '请填写 key 和 value')
      return
    }
    setLoading(true)
    try {
      const { data } = await api.post('/cdc-sync/tasks/debezium-config/batch/preview', body, { timeout: 90000 })
      setPreview(data?.data || {})
    } catch (e: any) {
      setPreview(null)
      message.error(e?.response?.data?.message || '预览失败')
    } finally {
      setLoading(false)
    }
  }

  async function submit() {
    if (!preview?.submit?.length) {
      message.warning('没有需要提交的任务')
      return
    }
    if (preview.approval_required !== false && !reviewer) {
      message.warning('请选择审核人')
      return
    }
    setSubmitting(true)
    try {
      const { data } = await api.post('/cdc-sync/tasks/debezium-config/batch', payload(), { timeout: 90000, silent: true })
      const failed = (data?.data?.failed || []) as TaskView[]
      const base = data?.message || '已提交'
      if (failed.length) {
        message.warning(`${base}；未提交：${failed.map((row) => row.name || row.id).join('、')}`)
      } else {
        message.success(base)
      }
      onSubmitted()
      onClose()
    } catch (e: any) {
      message.error(e?.response?.data?.message || '提交失败')
    } finally {
      setSubmitting(false)
    }
  }

  function renderTasks(title: string, rows?: TaskView[]) {
    if (!rows?.length) return null
    return (
      <div style={{ marginTop: 8 }}>
        <div style={{ fontWeight: 600 }}>{title}</div>
        <ul style={{ margin: '4px 0 0', paddingLeft: 18 }}>
          {rows.map((row) => (
            <li key={row.id || row.name}>
              {row.name || row.id}
              {row.message ? `：${row.message}` : ''}
              {row.current?.length ? (
                <div className="muted">
                  {row.current.map((c) => `${c.connector} / ${c.key} = ${c.value}`).join('；')}
                </div>
              ) : null}
            </li>
          ))}
        </ul>
      </div>
    )
  }

  return (
    <Modal
      title={`批量修改 Debezium 配置（${tasks.length}）`}
      open={open}
      onCancel={onClose}
      width={760}
      destroyOnClose
      footer={[
        <Button key="cancel" onClick={onClose}>取消</Button>,
        <Button key="preview" loading={loading} onClick={() => void runPreview()}>预览</Button>,
        <Button key="ok" type="primary" loading={submitting} disabled={!preview?.submit?.length} onClick={() => void submit()}>
          {preview?.approval_required === false ? '提交执行' : '提交审核'}
        </Button>,
      ]}
    >
      <Space direction="vertical" style={{ width: '100%' }} size={8}>
        <div className="muted">已选 {tasks.map((t) => t.name).join('、') || '—'}</div>
        <Select
          value={op}
          style={{ width: 160 }}
          onChange={(v) => {
            setOp(v)
            setPreview(null)
          }}
          options={[
            { value: 'set', label: '新增或修改' },
            { value: 'delete', label: '删除' },
          ]}
        />
        {op === 'set' && (
          <>
            {items.map((it, i) => (
              <Space key={i} align="start">
                <AutoComplete
                  placeholder="选择或输入 key"
                  value={it.key}
                  style={{ width: 320 }}
                  options={keyOptions}
                  filterOption={(input, option) => String(option?.value || '').toLowerCase().includes(input.trim().toLowerCase())}
                  onChange={(text) => {
                    const next = items.slice()
                    next[i] = { ...it, key: text }
                    setItems(next)
                    setPreview(null)
                  }}
                />
                <Input
                  placeholder="value"
                  value={it.value}
                  style={{ width: 220 }}
                  onChange={(e) => {
                    const next = items.slice()
                    next[i] = { ...it, value: e.target.value }
                    setItems(next)
                    setPreview(null)
                  }}
                />
                <Button
                  disabled={items.length === 1}
                  onClick={() => setItems(items.filter((_, idx) => idx !== i))}
                >
                  移除
                </Button>
              </Space>
            ))}
            <Button onClick={() => setItems([...items, { key: '', value: '' }])}>添加一行</Button>
            {!keyRows.length && <div className="muted">这些任务没有已保存的可改 key，可以直接输入 key。</div>}
          </>
        )}
        {op === 'delete' && (
          <>
            {keyRows.length ? (
              <div style={{ maxHeight: 280, overflow: 'auto', border: '1px solid var(--ant-color-border-secondary, #f0f0f0)', borderRadius: 6, padding: 8 }}>
                {keyRows.map((row) => (
                  <div key={row.key} style={{ marginBottom: 8 }}>
                    <Checkbox
                      checked={deleteKeys.includes(row.key)}
                      onChange={(e) => {
                        setDeleteKeys(e.target.checked ? [...deleteKeys, row.key] : deleteKeys.filter((k) => k !== row.key))
                        setPreview(null)
                      }}
                    >
                      {row.key}
                    </Checkbox>
                    <div className="muted" style={{ paddingLeft: 24 }}>
                      {(row.tasks || []).map((t) => `${t.name || t.id} = ${t.value}`).join('；')}
                    </div>
                  </div>
                ))}
              </div>
            ) : (
              <div className="muted">这些任务没有可删除的配置项。</div>
            )}
          </>
        )}
        {keyFailed.length > 0 && (
          <Alert
            type="warning"
            showIcon
            message="有任务没有列入上面的 key"
            description={keyFailed.map((row) => `${row.name || row.id}：${row.message || '不可用'}`).join('；')}
          />
        )}
        <Select
          showSearch
          allowClear
          placeholder="审核人"
          style={{ width: 280 }}
          value={reviewer || undefined}
          options={reviewers.map((name) => ({ value: name, label: name }))}
          onChange={(v) => setReviewer(v || '')}
        />
        <div className="muted">
          {op === 'delete'
            ? '删除只要求 key 相同，各任务当前 value 可以不同。已经没有该 key 的任务会跳过。'
            : '已是相同 key/value 的任务会跳过，不再重复添加。key 已存在但 value 不同时，审核通过后改成这次填写的值。'}
        </div>
        {preview && (
          <>
            {(preview.skipped || []).length > 0 && (
              <Alert
                type="info"
                showIcon
                message={
                  op === 'delete'
                    ? '以下任务已经没有这些 key，已跳过'
                    : '以下任务已经有相同配置，已跳过'
                }
              />
            )}
            {renderTasks('将提交', preview.submit)}
            {renderTasks('已跳过', preview.skipped)}
            {renderTasks('不能提交', preview.failed)}
          </>
        )}
      </Space>
    </Modal>
  )
}
