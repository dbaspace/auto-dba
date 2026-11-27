import React, { useEffect, useState } from 'react'
import { Alert, Button, Input, Select, Switch, Tabs, message } from 'antd'
import api from '../../api/request'
import './archive.css'

type UserOption = { username: string; display_name?: string }

export default function Masking() {
  const [enabled, setEnabled] = useState(false)
  const [columns, setColumns] = useState<string[]>([''])
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)

  async function load() {
    setLoading(true)
    try {
      const { data } = await api.get('/config/query-mask')
      const cfg = data.data || {}
      const cols = Array.isArray(cfg.columns) ? cfg.columns.map((c: unknown) => String(c)) : []
      setEnabled(!!cfg.enabled)
      setColumns(cols.length ? cols : [''])
    } catch (e: any) {
      message.error(e?.response?.data?.message || '加载失败')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    load()
  }, [])

  function setColumn(i: number, value: string) {
    setColumns((prev) => prev.map((c, idx) => (idx === i ? value : c)))
  }

  async function save() {
    setSaving(true)
    try {
      const { data } = await api.put('/config/query-mask', { enabled, columns })
      const cfg = data.data || {}
      const cols = Array.isArray(cfg.columns) ? cfg.columns : []
      setEnabled(!!cfg.enabled)
      setColumns(cols.length ? cols : [''])
      message.success(cfg.enabled ? '已启用，下次查询按这些列名脱敏' : '已关闭，列名已保留')
    } catch (e: any) {
      message.error(e?.response?.data?.message || '保存失败')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="archive-shell">
      <div className="gray-page">
        <h1>敏感数据脱敏</h1>
        <Tabs
          items={[
            {
              key: 'columns',
              label: '脱敏列',
              children: (
                <>
                  <Alert
                    type="info"
                    showIcon
                    className="mb"
                    message="只作用于数据库查询结果。填写表字段名，大小写不必一致。mobile AS mob、t.mobile 都会按 mobile 脱敏；配置 card 时 carD、Card 也会脱敏。别名本身不会单独触发脱敏。命中的值显示为 ***。"
                  />
                  <div className="mb" style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
                    <Switch checked={enabled} loading={loading} onChange={setEnabled} />
                    <span>启用脱敏</span>
                  </div>
                  <div style={{ maxWidth: 480 }}>
                    {columns.map((col, i) => (
                      <div key={i} style={{ display: 'flex', gap: 8, marginBottom: 8 }}>
                        <Input
                          value={col}
                          placeholder="列名，可用逗号分隔多个"
                          onChange={(e) => setColumn(i, e.target.value)}
                        />
                        <Button
                          disabled={columns.length === 1 && !col}
                          onClick={() => setColumns((prev) => (prev.length === 1 ? [''] : prev.filter((_, idx) => idx !== i)))}
                        >
                          删除
                        </Button>
                      </div>
                    ))}
                    <Button onClick={() => setColumns((prev) => [...prev, ''])}>添加列名</Button>
                  </div>
                  <div className="toolbar" style={{ marginTop: 16 }}>
                    <Button type="primary" loading={saving} onClick={save}>
                      保存
                    </Button>
                  </div>
                </>
              ),
            },
            {
              key: 'approvers',
              label: '导出审批人',
              children: <DqlApproverSettings />,
            },
          ]}
        />
      </div>
    </div>
  )
}

function DqlApproverSettings() {
  const [users, setUsers] = useState<UserOption[]>([])
  const [dba, setDba] = useState<string[]>([])
  const [security, setSecurity] = useState<string[]>([])
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)

  async function load() {
    setLoading(true)
    try {
      const { data } = await api.get('/config/dql-approvers', { params: { catalog: '1' } })
      const cfg = data.data || {}
      setUsers(Array.isArray(cfg.users) ? cfg.users : [])
      setDba(Array.isArray(cfg.dba) ? cfg.dba : [])
      setSecurity(Array.isArray(cfg.security) ? cfg.security : [])
    } catch (e: any) {
      message.error(e?.response?.data?.message || '加载失败')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    load()
  }, [])

  async function save() {
    setSaving(true)
    try {
      const { data } = await api.put('/config/dql-approvers', { dba, security })
      const cfg = data.data || {}
      setDba(Array.isArray(cfg.dba) ? cfg.dba : [])
      setSecurity(Array.isArray(cfg.security) ? cfg.security : [])
      message.success('已保存导出审批人')
    } catch (e: any) {
      message.error(e?.response?.data?.message || '保存失败')
    } finally {
      setSaving(false)
    }
  }

  const options = users.map((u) => ({
    value: u.username,
    label: u.display_name ? `${u.username}（${u.display_name}）` : u.username,
  }))

  return (
    <>
      <Alert
        type="info"
        showIcon
        className="mb"
        message="数据导出超过 500 行，或关闭敏感列加密时，要指定 DBA 审批人和安全审批人。两边都可以选多人。名单里的人即使不是工单所属租户的成员，也能审批对应那一关。"
      />
      <div style={{ maxWidth: 560 }}>
        <div className="mb">
          <div className="mb-sm">DBA 审批人</div>
          <Select
            mode="multiple"
            allowClear
            showSearch
            optionFilterProp="label"
            loading={loading}
            style={{ width: '100%' }}
            placeholder="选择 DBA 审批人"
            value={dba}
            options={options}
            onChange={setDba}
          />
        </div>
        <div className="mb">
          <div className="mb-sm">安全审批人</div>
          <Select
            mode="multiple"
            allowClear
            showSearch
            optionFilterProp="label"
            loading={loading}
            style={{ width: '100%' }}
            placeholder="选择安全审批人"
            value={security}
            options={options}
            onChange={setSecurity}
          />
        </div>
        <Button type="primary" loading={saving} onClick={save}>
          保存
        </Button>
      </div>
    </>
  )
}
