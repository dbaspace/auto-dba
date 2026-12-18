import { describe, expect, it } from 'vitest'
import { configChanged, mergeConfig, parseConfig, previewConfig, validateKeys } from './cdcConfigImport'

describe('Debezium 配置粘贴', () => {
  it('逐行解析并保留表达式、等号、逗号和正则反斜线', () => {
    expect(parseConfig("# comment\r\n\n filter = value.op != 'd'\r\ntables=public.a\\d+,public.b\nempty=")).toEqual([
      { key: 'filter', value: "value.op != 'd'" },
      { key: 'tables', value: 'public.a\\d+,public.b' },
      { key: 'empty', value: '' },
    ])
  })
  it('读取 JSON 对象和片段，保留数字精度和字符串空格', () => {
    const data = '"a":false, "b":9007199254740993, "c":" a,b=1 "'
    const expected = [{key: 'a', value:'false'}, {key:'b', value:'9007199254740993'}, {key:'c',value:' a,b=1 '}]
    expect(parseConfig('{' + data + '}')).toEqual(expected)
    expect(parseConfig(data + ',', 'json')).toEqual(expected)
  })
  it('解析引号和转义字符', () => {
    const value = 'a"b\\c\n,d'
    expect(parseConfig(JSON.stringify({x: value}))).toEqual([{key:'x', value}])
  })
  it.each(['a=1\n a =2', '{"a":1,"\\u0061":2}', '"a":1," a ":3'])('拒绝重复键 %s', input => {
    expect(() => parseConfig(input)).toThrow('重复')
  })
  it.each(['', '=oops', '{}', '{"a":1,}', '"x":[]', '{"x":null}', '{"x":{}}', '"":1', '{"x":1', 'x=1\nbad'])(
    '拒绝不合法的输入 %s', input => expect(() => parseConfig(input)).toThrow(),
  )
  it('报告原始行号并检查手动输入的重复项', () => {
    expect(() => parseConfig('\n# comment\nbad')).toThrow('第 3 行')
    expect(() => validateKeys([{key:'a',value:''},{key:' a',value:'2'}])).toThrow('重复')
  })
})

describe('Debezium 配置合并', () => {
  const rows = [
    {id:'1',key:'mode',value:'rewrite',isNew:false},
    {id:'2',key:'manual',value:'unsaved',isNew:true},
    {id:'3',key:'same',value:'true',isNew:false},
  ]
  const entries = parseConfig('mode=drop\nsame=true\nnew=false')
  it('覆盖保留行 ID，新增只追加一次，保留未提交的手工编辑', () => {
    const changes = previewConfig(rows, entries, true)
    expect(changes.map(c => c.action)).toEqual(['覆盖','无变化','新增'])
    const result = mergeConfig(rows, changes, () => '4')
    expect(result).toEqual([{...rows[0],value:'drop'},rows[1],rows[2],{id:'4',key:'new',value:'false',isNew:true}])
    expect(rows[0].value).toBe('rewrite')
    expect(previewConfig(result, entries, true).every(c => c.action === '无变化')).toBe(true)
    const original = {mode:'drop', manual:'unsaved', same:'true', new:'false'}
    expect(configChanged(result, original)).toBe(false)
    expect(configChanged(rows, original)).toBe(true)
    expect(configChanged(result, {...original, mode:'rewrite'})).toBe(true)
  })
  it('取消覆盖时仍可新增，允许显式清空普通值', () => {
    expect(previewConfig(rows, entries, false).map(c => c.action)).toEqual(['跳过','无变化','新增'])
    const changes = previewConfig(rows, parseConfig('mode='), true)
    expect(mergeConfig(rows, changes, () => '4')[0].value).toBe('')
  })
  it.each(['***','********',''])('敏感占位符不会写入配置 %s', value => {
    const secret = [{key:'database.password',value}]
    expect(previewConfig([{key:'database.password', value:'draft'}], secret, true)[0].action).toBe('跳过')
    expect(() => previewConfig([], secret, true)).toThrow('占位符')
  })
})
