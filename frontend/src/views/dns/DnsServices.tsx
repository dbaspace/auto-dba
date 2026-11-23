import React, { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Button, Card, Form, Input, Modal, Popconfirm, Space, Tag, Tooltip, message } from 'antd'
import ResponsiveTable from '../../components/ResponsiveTable'
import Auth from '../../components/Auth'
import api from '../../api/request'
import { Perm } from '../../hooks/usePermission'
import { DnsNodeRow, DnsService, errMsg, fmtTime, loadServices } from './dnsApi'

function beatTag(r: DnsNodeRow, now: number) {
  if (!r.updated_time) return <Tooltip title="解析库里还没有这台节点的心跳"><Tag>未上报</Tag></Tooltip>
  return (
    <Tooltip title={`最近心跳 ${fmtTime(r.updated_time)}`}>
      {r.online ? <Tag color="green">在线</Tag> : <Tag color="red">离线 {now - r.updated_time}s</Tag>}
    </Tooltip>
  )
}

function syncTag(r: DnsNodeRow) {
  if (!r.updated_time) return '-'
  return r.synced ? <Tag color="green">已同步</Tag> : <Tag color="orange">落后 {Math.max(0, r.change_time - r.data_updated_time)}s</Tag>
}

/** DNS 管理 · 服务：本平台部署成功和接管的已有 DNS。记录、域与范围仍在原页面维护，所有服务应答同一份记录。 */
export default function DnsServices() {
  const navigate = useNavigate()
  const [services, setServices] = useState<DnsService[]>([])
  const [unmanaged, setUnmanaged] = useState<DnsNodeRow[]>([])
  const [loading, setLoading] = useState(false)
  const [selected, setSelected] = useState<string[]>([])
  const [adoptOpen, setAdoptOpen] = useState(false)
  const [saving, setSaving] = useState(false)
  const [form] = Form.useForm()

  async function load() {
    setLoading(true)
    try {
      const r = await loadServices()
      setServices(r.services)
      setUnmanaged(r.unmanaged)
      setSelected((s) => s.filter((ip) => r.unmanaged.some((n) => n.ip === ip)))
    } catch (e) {
      message.error(errMsg(e, '加载服务失败'))
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => { load() }, [])

  function openAdopt() {
    const first = unmanaged.find((n) => n.ip === selected[0])
    form.setFieldsValue({ name: first?.name || '', listen: '0.0.0.0:53', upstream: '' })
    setAdoptOpen(true)
  }

  async function adopt() {
    const v = await form.validateFields()
    setSaving(true)
    try {
      await api.post('/dns/services/adopt', { name: v.name, hosts: selected, listen: v.listen, upstream: v.upstream })
      message.success('已接管')
      setAdoptOpen(false)
      setSelected([])
      load()
    } catch (e) {
      message.error(errMsg(e, '接管失败'))
    } finally {
      setSaving(false)
    }
  }

  async function release(s: DnsService) {
    try {
      await api.delete(`/dns/services/${s.id}`)
      message.success('已解除接管')
      load()
    } catch (e) {
      message.error(errMsg(e, '解除失败'))
    }
  }

  const now = Math.floor(Date.now() / 1000)
  const nodeColumns = [
    { title: '主机', dataIndex: 'host', render: (v: string, r: DnsNodeRow) => v || r.ip },
    { title: '心跳 IP', dataIndex: 'ip', render: (v: string, r: DnsNodeRow) => (r.updated_time ? v : '-') },
    { title: '名称', dataIndex: 'name', render: (v: string) => v || '-' },
    { title: '心跳', dataIndex: 'online', render: (_: unknown, r: DnsNodeRow) => beatTag(r, now) },
    { title: '数据同步', dataIndex: 'synced', render: (_: unknown, r: DnsNodeRow) => syncTag(r) },
    { title: '最近加载', dataIndex: 'data_updated_time', render: (v: number) => fmtTime(v) },
  ]

  return (
    <Space direction="vertical" style={{ width: '100%' }} size={16}>
      <Card
        title="DNS 服务"
        size="small"
        extra={<Space><Button onClick={() => navigate('/ops/cluster-deploy/dns')}>集群部署 DNS</Button><Button onClick={load}>刷新</Button></Space>}
      >
        <ResponsiveTable
          rowKey="id"
          loading={loading}
          dataSource={services}
          pagination={false}
          locale={{ emptyText: '还没有关联的服务。部署成功的 DNS 会自动出现在这里，已有 DNS 可在下方或集群部署中接管。' }}
          expandable={{
            expandedRowRender: (s: DnsService) => (
              <ResponsiveTable rowKey={(r: DnsNodeRow) => r.ip + (r.host || '')} size="small" pagination={false} dataSource={s.nodes} columns={nodeColumns} />
            ),
          }}
          columns={[
            { title: '名称', dataIndex: 'name' },
            {
              title: '来源', dataIndex: 'source',
              render: (v: string) => (v === 'adopt' ? <Tooltip title="接管的已有服务，平台不安装、不改写 Corefile"><Tag color="purple">接管</Tag></Tooltip> : <Tag color="blue">部署</Tag>),
            },
            { title: '监听', dataIndex: 'listen' },
            { title: '上游', dataIndex: 'upstream', render: (v: string) => v || '-' },
            { title: '节点在线', dataIndex: 'online_count', render: (v: number, s: DnsService) => `${v}/${s.node_count}` },
            {
              title: '解析库', dataIndex: 'db_connected',
              render: (v: boolean) => (v ? <Tag color="green">已连上</Tag> : (
                <Tooltip title="节点还没有向本平台解析库写心跳。记录可以先增删改，等节点的 Corefile 使用本平台解析库后才会应答。">
                  <Tag color="orange">未连上解析库</Tag>
                </Tooltip>
              )),
            },
            {
              title: '操作',
              render: (_: unknown, s: DnsService) => (
                <Space size={0} wrap>
                  <Button type="link" size="small" onClick={() => navigate('/dns/records')}>解析记录</Button>
                  <Button type="link" size="small" onClick={() => navigate('/dns/zones')}>域与范围</Button>
                  {s.source === 'adopt' ? (
                    <Auth urn={Perm.dns.delete}>
                      <Popconfirm title="解除接管只删除登记，不停止进程，不删解析记录。" onConfirm={() => release(s)}>
                        <Button type="link" size="small" danger>解除接管</Button>
                      </Popconfirm>
                    </Auth>
                  ) : (
                    <Button type="link" size="small" onClick={() => navigate('/ops/cluster-deploy/dns')}>升级 / 重装</Button>
                  )}
                </Space>
              ),
            },
          ]}
        />
        <div style={{ color: '#8c8c8c', fontSize: 12, marginTop: 8 }}>
          解析记录全平台一份，所有服务一起应答。在「解析记录」「域与范围」里改动后，已连上解析库的节点约 5 秒内加载。
        </div>
      </Card>

      <Card
        title="未接管节点"
        size="small"
        extra={<Auth urn={Perm.dns.create}><Button type="primary" disabled={!selected.length} onClick={openAdopt}>接管所选</Button></Auth>}
      >
        <ResponsiveTable
          rowKey="ip"
          loading={loading}
          dataSource={unmanaged}
          pagination={false}
          rowSelection={{ selectedRowKeys: selected, onChange: (keys) => setSelected(keys.map(String)) }}
          locale={{ emptyText: '没有未接管的心跳节点' }}
          columns={[
            { title: '心跳 IP', dataIndex: 'ip' },
            { title: '名称', dataIndex: 'name', render: (v: string) => v || '-' },
            { title: '心跳', dataIndex: 'online', render: (_: unknown, r: DnsNodeRow) => beatTag(r, now) },
            { title: '数据同步', dataIndex: 'synced', render: (_: unknown, r: DnsNodeRow) => syncTag(r) },
          ]}
        />
        <div style={{ color: '#8c8c8c', fontSize: 12, marginTop: 8 }}>
          这些节点已经在向本平台解析库写心跳，但还不属于任何服务。勾选后填写服务名称即可接管，多个节点可以收成一条服务。还没连上解析库的已有 DNS，请到集群部署 DNS 的「接管已有」登记。
        </div>
      </Card>

      <Modal title={`接管 ${selected.length} 个节点`} open={adoptOpen} onOk={adopt} confirmLoading={saving} onCancel={() => setAdoptOpen(false)} destroyOnClose>
        <Form form={form} layout="vertical" preserve={false}>
          <Form.Item name="name" label="服务名称" rules={[{ required: true, message: '请填写服务名称' }]}><Input /></Form.Item>
          <Form.Item name="listen" label="监听地址" extra="只用于记录与解析测试，不改写节点上的配置"><Input placeholder="0.0.0.0:53" /></Form.Item>
          <Form.Item name="upstream" label="上游 DNS"><Input placeholder="可不填，例如 223.5.5.5:53" /></Form.Item>
          <div style={{ color: '#8c8c8c', fontSize: 12 }}>节点：{selected.join('、')}</div>
        </Form>
      </Modal>
    </Space>
  )
}
