import { useState } from 'react'
import { Button, Dropdown, Space, Tooltip } from 'antd'
import { DownOutlined, UndoOutlined } from '@ant-design/icons'

const MIN = 12
const MAX = 24
const DEFAULT = 15
const items = Array.from({ length: MAX - MIN + 1 }, (_, i) => ({
  key: String(MIN + i), label: (MIN + i) + 'px',
}))

function readSize(key: string) {
  try {
    const n = Number(key && localStorage.getItem(key))
    if (Number.isInteger(n) && n >= MIN && n <= MAX) return n
  } catch { /* 浏览器禁止本地存储 */ }
  return DEFAULT
}

export function useQueryFontSize(userId: string) {
  const key = userId && 'auto-dba-query-font-size.' + userId
  const [setting, setSetting] = useState(() => ({ key, size: readSize(key) }))
  if (setting.key !== key) setSetting({ key, size: readSize(key) })

  function change(size: number) {
    setSetting({ key, size })
    try {
      if (key) localStorage.setItem(key, String(size))
    } catch { /* 仍在当前页面生效 */ }
  }
  return { size: setting.size, change }
}

// 运行按钮只读取仍有焦点的选区。点击字号按钮和弹出菜单时都保留编辑器焦点。
export function QueryFontSize({ size, change }: ReturnType<typeof useQueryFontSize>) {
  return (
    <div className="query-font-size" role="group" aria-label="SQL 字号" onMouseDown={(e) => e.preventDefault()}>
      <Space.Compact size="small">
        <Tooltip title="缩小字号">
          <Button aria-label="缩小字号" disabled={size <= MIN} onClick={() => change(size - 1)}>A−</Button>
        </Tooltip>
        <Dropdown trigger={['click']} menu={{
          items, selectable: true, selectedKeys: [String(size)],
          style: { maxHeight: 'min(300px, 45vh)', overflowY: 'auto' },
          onClick: ({ key }) => change(Number(key)),
        }}>
          <Button aria-label={`SQL 字号 ${size}px`}>{size}px <DownOutlined /></Button>
        </Dropdown>
        <Tooltip title="放大字号">
          <Button aria-label="放大字号" disabled={size >= MAX} onClick={() => change(size + 1)}>A+</Button>
        </Tooltip>
      </Space.Compact>
      <Tooltip title={`恢复默认字号 ${DEFAULT}px`}>
        <Button size="small" type="text" aria-label="恢复默认字号" icon={<UndoOutlined />} onClick={() => change(DEFAULT)} />
      </Tooltip>
    </div>
  )
}
