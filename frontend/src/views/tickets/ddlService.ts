export type ServiceOption = { id: string; name: string }
export type ServiceView = {
  required: boolean
  require_test_ticket?: boolean
  suggested?: string[]
  split?: boolean
  locked?: boolean
  message?: string
  service_id?: string
  services?: ServiceOption[]
}

export function validServiceView(view?: { required?: unknown; require_test_ticket?: unknown }): boolean {
  return typeof view?.required === 'boolean' &&
    (view.require_test_ticket === undefined || typeof view.require_test_ticket === 'boolean')
}

// Explicit source orders still validate their original ticket when the manual field is hidden.
export function testTicketPolicy(env: string, source: string, view?: ServiceView) {
  const production = env === 'prod'
  const required = view?.require_test_ticket !== false
  return {
    showPicker: production && required,
    match: production && (required || !!source),
    expected: production && view?.require_test_ticket !== undefined ? required : undefined,
  }
}

export function splitServiceIds(raw: string): string[] {
  return [...new Set(String(raw || '').split(',').map((it) => it.trim()).filter(Boolean))].sort()
}

export function joinServiceIds(ids: string[]): string {
  return splitServiceIds(ids.join(',')).join(',')
}

// A manual multi-service selection is atomic. Never silently submit a subset
// when a grant disappears or the target databases change.
export function resolveService(view: ServiceView | undefined, picked?: string[], filter?: string) {
  if (!view?.required) return { id: '', hint: '' }
  if (view.locked) return { id: view.service_id || '', hint: '当前 SQL 已按历史变更锁定服务' }
  const valid = (id: string) => view.services?.some((s) => s.id === id)
  if (picked !== undefined) {
    return picked.every(valid)
      ? { id: joinServiceIds(picked), hint: '' }
      : { id: '', hint: '原选服务已不可用，请重新选择全部服务' }
  }
  const suggested = view.suggested || []
  if (filter && suggested.includes(filter) && valid(filter)) return { id: filter, hint: '已沿用筛选数据库时选择的服务' }
  if (suggested.length === 1 && valid(suggested[0])) return { id: suggested[0], hint: '已选中目标库唯一绑定的可用服务，可调整' }
  return { id: '', hint: '' }
}

export function serviceBlock(view: ServiceView | undefined, selection: string, failed: boolean): string {
  if (failed) return '服务配置加载失败，请重试'
  if (!view) return '正在核对服务配置…'
  if (view.message) return view.message
  if (!view.required) return ''
  return selection ? '' : '请先选择服务'
}
