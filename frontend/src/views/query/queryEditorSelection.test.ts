import { describe, expect, it, vi } from 'vitest'
import { highlightSql } from '../../utils/highlightSql'
import { applyQuerySelection, queryEditorText, type QueryEditorSelection } from './queryEditorSelection'

const lines = Array.from({ length: 100 }, (_, i) => {
  const id = String(i).padStart(3, '0')
  return `${i === 2 || i === 12 ? '-- ' : ''}SELECT id_${id} as key_${id},`
})
const sql = lines.join('\n')

function editor(value = sql) {
  const el = {
    value, selectionStart: 0, selectionEnd: 0,
    ownerDocument: { activeElement: { tagName: 'BUTTON' } },
    focus: vi.fn(),
    setSelectionRange(start: number, end: number) {
      this.selectionStart = start
      this.selectionEnd = end
    },
  }
  return el as unknown as HTMLTextAreaElement
}

function runSelection(request: AbortController): QueryEditorSelection {
  const start = sql.indexOf('id_047')
  return { kind: 'run', key: 'a', sql, start, end: start + 6, request }
}

describe('查询编辑区的换行和选区', () => {
  it.each(['\n', '\r\n', '\r'])('单行注释结束于 %j 时高亮层与输入框逐字一致', sep => {
    const text = queryEditorText(lines.join(sep))
    expect(text).toBe(sql)
    const rendered = highlightSql(text).replace(/<\/?span[^>]*>/g, '')
    expect(rendered).toBe(sql)
    expect(rendered.split('\n')[48]).toBe(lines[48])
  })

  it('混合换行仅统一换行符，保留空行、缩进、中文、表情和尾行', () => {
    expect(queryEditorText('\r\n\t-- 示例🙂\r  SELECT 1  \n\r\n')).toBe('\n\t-- 示例🙂\n  SELECT 1  \n\n')
  })

  it('重复载入相同正文时各定位一次，草稿回传不再跳尾', () => {
    const el = editor()
    for (let i = 0; i < 2; i++) {
      const slot = { current: { kind: 'load', key: 'a', sql: queryEditorText(lines.join('\r\n')) } as QueryEditorSelection }
      applyQuerySelection(slot, el, 'a', null)
      expect(el.selectionStart).toBe(sql.length)
      const pos = sql.indexOf('id_050')
      el.setSelectionRange(pos, pos)
      applyQuerySelection(slot, el, 'a', null)
      expect(el.selectionStart).toBe(pos)
    }
  })

  it('不在文本下一次匹配时补做过期的载入定位', () => {
    const el = editor('new draft')
    const slot = { current: { kind: 'load', key: 'a', sql } as QueryEditorSelection }
    applyQuerySelection(slot, el, 'a', null)
    el.value = sql
    applyQuerySelection(slot, el, 'a', null)
    expect(el.selectionStart).toBe(0)
  })

  it('运行按钮失焦后恢复选区，用户移动光标后不能再次恢复旧范围', () => {
    const el = editor()
    const request = new AbortController()
    const slot = { current: runSelection(request) }
    applyQuerySelection(slot, el, 'a', request)
    expect(el.focus).toHaveBeenCalledOnce()
    expect(sql.slice(el.selectionStart, el.selectionEnd)).toBe('id_047')
    const pos = sql.indexOf('id_050') + 6
    el.setSelectionRange(pos, pos)
    applyQuerySelection(slot, el, 'a', request)
    expect([el.selectionStart, el.selectionEnd]).toEqual([pos, pos])
  })

  it.each(['切换页签', '更换正文', '新请求', '取消请求', '聚焦其他输入框', '卸载'])('%s 后不抢焦点或选区', change => {
    const el = editor()
    const request = new AbortController()
    const slot = { current: runSelection(request) }
    if (change === '取消请求') request.abort()
    if (change === '更换正文') el.value += ' '
    if (change === '聚焦其他输入框') Object.assign(el.ownerDocument, { activeElement: { tagName: 'INPUT' } })
    applyQuerySelection(slot, change === '卸载' ? null : el, change === '切换页签' ? 'b' : 'a',
      change === '新请求' ? new AbortController() : request)
    expect(slot.current).toBeNull()
    expect(el.focus).not.toHaveBeenCalled()
    expect([el.selectionStart, el.selectionEnd]).toEqual([0, 0])
  })
})
