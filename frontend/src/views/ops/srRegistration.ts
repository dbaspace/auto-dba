export type DirectoryProbe = {
  host: string
  software_base?: string
  source?: string
  verified?: boolean
  meta_dir?: string
  sys_log_dir?: string
  data_root?: string
}

export function roleDirectory(base: unknown, role: 'fe' | 'be') {
  const p = String(base || '').trim().replace(/\/+$/, '')
  if (!p) return undefined
  return p.endsWith('/' + role) ? p : p + '/' + role
}

export function feDisplayState(status: string | undefined, live: { alive?: string; join?: string } | undefined, hasSnapshot: boolean) {
  if (!hasSnapshot) return status === 'pending' ? '待加入' : '状态未知'
  if (!live) return status === 'pending' ? '待加入' : '已脱离集群'
  if (live.alive === 'true') return '运行中'
  if (live.alive === 'false') return live.join === 'false' ? '未成功加入' : '离线'
  return '状态未知'
}
