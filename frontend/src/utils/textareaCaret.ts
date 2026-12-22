export function caretViewport(el: HTMLTextAreaElement): { top: number; left: number; lineHeight: number } {
  const div = document.createElement('div')
  const style = getComputedStyle(el)
  const props = ['fontFamily', 'fontSize', 'fontWeight', 'fontStyle', 'letterSpacing', 'lineHeight', 'textTransform', 'paddingTop', 'paddingRight', 'paddingBottom', 'paddingLeft', 'borderTopWidth', 'borderRightWidth', 'borderBottomWidth', 'borderLeftWidth', 'boxSizing', 'tabSize'] as const
  div.style.position = 'fixed'
  div.style.visibility = 'hidden'
  div.style.whiteSpace = 'pre-wrap'
  div.style.wordWrap = 'break-word'
  div.style.overflow = 'hidden'
  div.style.width = el.clientWidth + 'px'
  for (const prop of props) div.style[prop] = style[prop]
  div.textContent = el.value.slice(0, el.selectionStart || 0)
  const span = document.createElement('span')
  span.textContent = el.value.slice(el.selectionStart || 0) || '.'
  div.appendChild(span)
  document.body.appendChild(div)
  const host = el.getBoundingClientRect()
  const top = host.top + span.offsetTop - el.scrollTop
  const left = host.left + span.offsetLeft - el.scrollLeft
  document.body.removeChild(div)
  return { top, left, lineHeight: parseFloat(style.lineHeight) }
}
