import { describe, expect, it } from 'vitest'
import { feDisplayState,roleDirectory } from './srRegistration'

describe('FE 重新登记',()=>{
  it('保留完整根目录，避免重复追加 fe',()=>{
    for (const path of ['/home/dorisdb_base','/home/dorisdb_base/','/home/dorisdb_base/fe/']) {
      expect(roleDirectory(path,'fe')).toBe('/home/dorisdb_base/fe')
    }
    expect(roleDirectory('', 'fe')).toBeUndefined()
  })
  it('区分缺失、探测失败、尚未加入以及待加入',()=>{
    expect(feDisplayState('ready',undefined,true)).toBe('已脱离集群')
    expect(feDisplayState('ready',undefined,false)).toBe('状态未知')
    expect(feDisplayState('pending',undefined,true)).toBe('待加入')
    expect(feDisplayState('pending',{alive:'false',join:'false'},true)).toBe('未成功加入')
    expect(feDisplayState('ready',{alive:'false',join:'true'},true)).toBe('离线')
    expect(feDisplayState('stopped',{alive:'true'},true)).toBe('运行中')
  })
})
