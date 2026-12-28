import type { Release } from './ddlRelease'

export type IntentPolicy = { ordinary?: boolean; notice?: string; values?: string[]; basis?: string }
export type IntentPreview = {
  row: Release
  test: string
  epoch: number
  policy: IntentPolicy
  request: string
}

const ordinary = ['', '仅测试', '暂缓', '已废弃', '已替代']
const notice = '仅调整版本对照，不会执行 SQL 或改变发布门禁。'

export function intentChoices(row: Release, test: string, epoch: number, preview?: IntentPreview) {
  if (!test) return { values: ordinary, notice, proof: undefined }
  if (!preview || preview.row !== row || preview.test !== test || preview.epoch !== epoch) {
    return { values: [], notice: '正在核实测试目标归属及发布占用…', proof: undefined }
  }
  const { policy, request } = preview
  if (policy.ordinary) return { values: ordinary, notice, proof: undefined }
  const values = ordinary.filter(v => v !== '已替代' && policy.values?.includes(v))
  if (!values.length || !policy.basis || !request) {
    return { values: [], notice: policy.notice || '无法核实原工单，请刷新后重新打开弹窗。', proof: undefined }
  }
  return { values, notice: policy.notice || notice, proof: { basis: policy.basis, request_id: request } }
}

// Open production forms may still hold a previously valid selection.
// Notify them to rerun their own scoped match without sharing any ticket data.
const changes = new EventTarget()

export function watchIntentChanges(refresh: () => void) {
  changes.addEventListener('saved', refresh)
  return () => changes.removeEventListener('saved', refresh)
}

export function notifyIntentChange() {
  changes.dispatchEvent(new Event('saved'))
}
