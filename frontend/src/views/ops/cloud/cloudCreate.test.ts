import { describe, expect, it } from 'vitest'
import { applyCreateError, applyStepError, applySteps, cloudApplyPath, createBody, createDefaults, pgCreateError } from './cloudCreate'

const pgOk = {
  ...createDefaults('postgres'),
  account_id: 'a1',
  region: 'ap-guangzhou',
  vpc_id: 'vpc-1',
  subnet_id: 'subnet-1',
  zone: 'ap-guangzhou-3',
  standby_zone: 'ap-guangzhou-4',
  db_major_version: '15',
  spec_code: 'pg.s1',
  cpu: 2,
  memory_mb: 4096,
  admin_user: 'dbadmin',
  password_enc: 'Aa1!aaaa',
  password_confirm: 'Aa1!aaaa',
}
const specs = [{ spec_code: 'pg.s1', cpu: 2, memory_mb: 4096, max_storage_gb: 500 }]

describe('cloud apply steps', () => {
  it('paths and step layout per engine', () => {
    expect(cloudApplyPath('postgres')).toBe('/ops/cloud-apply?engine=postgres')
    expect(cloudApplyPath('host')).toBe('/ops/cloud-apply?engine=host')
    expect(cloudApplyPath('other')).toBe('/ops/cloud-apply?engine=postgres')
    expect(applySteps('postgres').map((s) => s.key)).toEqual(['account', 'network', 'spec', 'admin', 'confirm'])
    expect(applySteps('kafka').map((s) => s.key)).toEqual(['place', 'network', 'confirm'])
    expect(applySteps('mysql').map((s) => s.key)).toEqual(['place', 'spec', 'confirm'])
    expect(applySteps('host').map((s) => s.key)).toEqual(['place', 'spec', 'confirm'])
  })

  it('defaults match the old dialog', () => {
    expect(createDefaults('postgres')).toMatchObject({ action: 'create', disk_gb: 100, charge_type: 'POSTPAID_BY_HOUR', charset: 'UTF8', sync_mode: 'Semi-sync', instance_count: 1 })
    expect(createDefaults('kafka').disk_gb).toBe(200)
    expect(createDefaults('redis').disk_gb).toBeUndefined()
  })

  it('postgres next only checks the current step', () => {
    const v = { ...createDefaults('postgres'), account_id: 'a1' }
    expect(applyStepError('postgres', 'account', v, specs)).toBe('')
    expect(applyStepError('postgres', 'network', v, specs)).toBe('请选择地域')
    expect(applyStepError('postgres', 'account', { ...v, charge_type: 'PREPAID', period: 13 }, specs)).not.toBe('')
    expect(applyStepError('postgres', 'spec', { ...pgOk, disk_gb: 600 }, specs)).toContain('最大支持 500GB')
    expect(applyStepError('postgres', 'admin', { ...pgOk, password_confirm: 'x' }, specs)).toBe('两次输入的密码不一致')
    expect(pgCreateError(pgOk, specs)).toBe('')
    expect(applyCreateError('postgres', { ...pgOk, admin_user: 'postgres' }, specs)).toContain('管理员账号')
  })

  it('kafka and short forms keep the old required fields', () => {
    expect(applyStepError('kafka', 'place', { account_id: 'a1', name: 'k', zone: '' }, [])).toBe('请填写可用区 ID')
    expect(applyStepError('kafka', 'network', { vpc_id: 'v', subnet_id: 's', disk_gb: 0 }, [])).toBe('请填写磁盘')
    expect(applyCreateError('kafka', { account_id: 'a1', name: 'k', zone: '100003', vpc_id: 'v', subnet_id: 's', disk_gb: 200 }, [])).toBe('')
    expect(applyStepError('mysql', 'spec', { account_id: 'a1' }, [])).toBe('请选择规格')
    expect(applyCreateError('redis', { account_id: 'a1', cpu: 1, memory_mb: 1024 }, [])).toBe('')
  })

  it('body drops confirm password and maps postgres tags', () => {
    const body = createBody('postgres', { ...pgOk, tag_key: ' team ', tag_value: 'dba' })
    expect(body.password_confirm).toBeUndefined()
    expect(body.tag_key).toBeUndefined()
    expect(body.tags).toEqual([{ key: 'team', value: 'dba' }])
    expect(createBody('mysql', { action: 'create', tag_key: 'x' }).tags).toBeUndefined()
  })
})
