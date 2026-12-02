import React from 'react'
import { Checkbox } from 'antd'
import { sourcePrimaryLabel, type DomainSource } from '../../utils/instanceSource'

export default function SourceOptionList({
  sources,
  selected,
  onToggle,
}: {
  sources: DomainSource[]
  selected: Set<string>
  onToggle: (key: string) => void
}) {
  if (!sources.length) {
    return <div className="ds-select-empty">没有匹配的域名</div>
  }
  return (
    <div className="ds-select-options" role="listbox">
      {sources.map((source) => (
        <div
          key={source.key}
          className="ds-select-option"
          role="option"
          aria-selected={selected.has(source.key)}
          onMouseDown={(e) => e.preventDefault()}
          onClick={() => onToggle(source.key)}
        >
          <Checkbox className="ds-opt-check" checked={selected.has(source.key)} />
          <span className="ds-opt-main">{sourcePrimaryLabel(source)}</span>
        </div>
      ))}
    </div>
  )
}
