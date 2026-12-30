import { useEffect, useRef, useState } from 'react'
import { Alert, Card, Spin, message } from 'antd'
import api from '../../api/request'
import { useAppSelector } from '../../store'
import ClientAccessForm from './ClientAccessForm'
import { clientFailureMessage, type ClientDraft, type ClientOptions, type ClientRequest } from './clientApplication'
import { notifyClientTicketChange } from './useTicketRefresh'

const initialDraft: ClientDraft = { days: 90, reason: '', customSources: '' }

export default function ClientAccessApplyPage() {
  const active = useAppSelector((s) => s.tabs.activeKey.split('?')[0] === '/ops/client-access-apply')
  const [options, setOptions] = useState<ClientOptions>()
  const [draft, setDraft] = useState(initialDraft)
  const [submitting, setSubmitting] = useState(false)
  const [formKey, setFormKey] = useState(0)
  const [error, setError] = useState('')
  const preview = useRef<AbortController>()
  const posting = useRef<AbortController>()

  async function refresh() {
    if (posting.current) return
    preview.current?.abort()
    const controller = new AbortController()
    preview.current = controller
    const { signal } = controller
    try {
      const { data } = await api.get('/client-access/apply-options', { silent: true, signal })
      if (signal.aborted) return
      const next: ClientOptions = data?.data
      if (!next?.blocked && !next?.blocked_code && !next?.preview_version) throw new Error()
      setError('')
      setOptions(next)
    } catch (e: any) {
      if (signal.aborted) return
      const hint = clientFailureMessage(e.response?.data?.message) || '申请状态读取失败，请稍后切回页面重试。'
      setError(hint)
      // 已取得回执时保留单号和提交限制，未知结果也不能使用旧版本重发。
      setOptions((prev) => prev && {
        ...prev, active_pat_count: null,
        blocked: prev.blocked === '正在核对申请状态…' ? hint : prev.blocked,
      })
    }
  }

  useEffect(() => () => {
    posting.current?.abort()
    preview.current?.abort()
  }, [])

  useEffect(() => {
    if (!active) return
    void refresh()
    const onFocus = () => void refresh()
    window.addEventListener('focus', onFocus)
    return () => {
      preview.current?.abort()
      window.removeEventListener('focus', onFocus)
    }
  }, [active])

  async function submit(request: ClientRequest) {
    if (!active || posting.current || options?.blocked || options?.blocked_code) return
    preview.current?.abort()
    const controller = new AbortController()
    posting.current = controller
    setSubmitting(true)
    try {
      const { data } = await api.post('/client-access/apply', request, { silent: true, signal: controller.signal })
      if (controller.signal.aborted) return
      const ticket = data?.data?.ticket_no
      if (!ticket) throw new Error()
      setDraft(initialDraft)
      setFormKey((key) => key + 1)
      setOptions((prev) => prev && { ...prev, blocked: `已有待审工单 ${ticket}，申请租户为 ${prev.tenant}` })
      message.success(`工单 ${ticket} 已提交`)
      notifyClientTicketChange('submitted')
    } catch (e: any) {
      if (controller.signal.aborted) return
      message.error(clientFailureMessage(e.response?.data?.message) || '未确认提交结果，请在工单列表查看。')
      setOptions((prev) => prev && { ...prev, blocked: '正在核对申请状态…' })
    } finally {
      if (!controller.signal.aborted) {
        posting.current = undefined
        setSubmitting(false)
        void refresh()
      }
    }
  }

  return (
    <Card className="client-access-apply" aria-label="客户端访问申请">
      {options ? (
        <ClientAccessForm key={formKey} options={options} draft={draft} onChange={setDraft} submitting={submitting} onSubmit={submit} />
      ) : error ? <Alert type="warning" showIcon message={error} /> : <Spin />}
    </Card>
  )
}
