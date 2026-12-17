interface Credentials {
  id?: string
  username?: string
  password?: string
  password_set?: boolean
  clear_password?: boolean
}

// Saving and testing must send the same password intent.
export function clickHouseCredentials(form: Credentials) {
  const username = form.username?.trim() || 'default'
  if (form.id && form.password_set && form.clear_password) return { username, clear_password: true }
  if (form.password?.trim()) return { username, password: form.password }
  return { username }
}

export const protocols = [
  { value: 'auto', label: '自动识别' },
  { value: 'native', label: 'Native TCP' },
  { value: 'native_tls', label: 'Native TLS' },
  { value: 'http', label: 'HTTP' },
  { value: 'https', label: 'HTTPS' },
]

const protocolTag = /^clickhouse_protocol\s*=/i
export const isProtocolTag = (tag: string) => protocolTag.test(tag.trim())

export function initialProtocol(id?: string, tags: string[] = []) {
  const tag = tags.find(isProtocolTag)
  return tag ? tag.split('=')[1].trim().toLowerCase() : id ? 'legacy' : 'auto'
}

export function protocolTags(tags: string[], mode: string) {
  const others = tags.filter(tag => !isProtocolTag(tag))
  return [...others, 'clickhouse_protocol=' + mode]
}

export function clickHouseTarget(mode: string, port?: number) {
  if (!port || port < 1 || port > 65535) return { error: '请填写有效端口' }
  if (mode === 'legacy') return { label: 'HTTP', port: [9000, 9009, 9440].includes(port) ? 8123 : port }
  if (mode === 'auto') {
    if (port === 9009) return { error: '9009 通常用于节点间通信，请填写客户端端口或明确选择自定义协议' }
    const byPort: Record<number, string> = { 9000: 'native', 9440: 'native_tls', 8123: 'http', 8443: 'https' }
    mode = byPort[port]
    if (!mode) return { error: '使用非标准端口时，请手动选择连接协议' }
  }
  const label = protocols.find(p => p.value === mode)?.label
  return label ? { label, port } : { error: '请选择有效的连接协议' }
}
