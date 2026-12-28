export const ddlPageSizes = [10, 30, 50, 100, 200]

export function ddlPageSizeKey(user: { id?: string; current_tenant?: unknown; tenant_id?: unknown }) {
  const tenant = (user.current_tenant as { id?: string } | undefined)?.id || user.tenant_id
  if (!user.id || typeof tenant !== 'string' || !tenant) return
  return 'ddl-release.page-size:' + JSON.stringify([user.id, tenant])
}

export function readDdlPageSize(key?: string) {
  if (key) {
    try {
      const saved = window.localStorage.getItem(key)
      return ddlPageSizes.find(size => String(size) === saved) ?? 10
    } catch {
      // Storage may be blocked by the browser.
    }
  }
  return 10
}

export function saveDdlPageSize(key: string | undefined, size: number) {
  if (!key || !ddlPageSizes.includes(size)) return
  try {
    window.localStorage.setItem(key, String(size))
  } catch {
    // The current board can still use the selected size.
  }
}

const statusOrder = [
  '待提交生产单', '待核实', '待审批', '执行失败', '部分发布', '部分执行',
  '待执行', '定时执行', '执行中', '发布中', '测试已完成', '执行成功',
  '生产已执行', '已上线', '历史已执行', '已停止', '已取消', '已拒绝',
]

export function ddlStatusOptions(counts: Record<string, number>, selected: string) {
  const remaining = new Set(Object.keys(counts))
  if (selected) remaining.add(selected)
  remaining.delete('')
  const ordered = statusOrder.filter(status => remaining.delete(status))
  return ['', ...ordered, ...Array.from(remaining).sort()]
}
