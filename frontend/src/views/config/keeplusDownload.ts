export interface KeeplusFile {
  name: string
  label: string
}

export const KEEPLUS_FILES: KeeplusFile[] = [
  { name: 'keeplus-darwin-arm64', label: 'macOS Apple 芯片' },
  { name: 'keeplus-darwin-amd64', label: 'macOS Intel' },
  { name: 'keeplus-linux-amd64', label: 'Linux amd64' },
  { name: 'keeplus-linux-arm64', label: 'Linux arm64' },
]

/** 根据浏览器给出的系统和芯片选择对应文件。芯片未知时不猜测。 */
export function matchKeeplusName(platform: string, architecture: string): string {
  const p = platform.toLowerCase()
  const a = architecture.toLowerCase()
  const mac = p.includes('mac')
  const linux = p.includes('linux')
  if (!mac && !linux) return ''
  if (!a) return ''
  const arm = a.includes('arm') || a.includes('aarch64')
  if (mac) return arm ? 'keeplus-darwin-arm64' : 'keeplus-darwin-amd64'
  return arm ? 'keeplus-linux-arm64' : 'keeplus-linux-amd64'
}
