import { describe, expect, it } from 'vitest'
import { domainMatchesKeyword, domainOptionSearch, domainSelectFilter, keywordIncludes, sourceMatchesKeyword, sourceSearchText } from './keywordMatch'

const domain = 'pg.archives.sea.restosuite.ai'

describe('keywordIncludes', () => {
  const dbs = [
    { name: 'curiosity_guardian', domain },
    { name: 'db_ai', domain },
    { name: 'db_any_data_hub', domain },
    { name: 'db_bo_archives', domain },
  ]

  it('matches the database name and skips names that only share the domain', () => {
    const hit = dbs.filter((d) => keywordIncludes(d.name, 'archive')).map((d) => d.name)
    expect(hit).toEqual(['db_bo_archives'])
  })

  it('treats an empty keyword as match-all', () => {
    expect(dbs.filter((d) => keywordIncludes(d.name, '  '))).toHaveLength(dbs.length)
  })

  it('is case insensitive', () => {
    expect(keywordIncludes('DB_BO_Archives', 'archive')).toBe(true)
  })
})

describe('sourceMatchesKeyword', () => {
  it('matches the instance name when the domain does not contain the keyword', () => {
    const source = { domain: 'pg.pay.example', name: '归档实例' }
    expect(sourceMatchesKeyword(source, '归档')).toBe(true)
    expect(sourceMatchesKeyword(source, 'archive')).toBe(false)
  })

  it('still matches the domain', () => {
    const source = { domain, name: 'order' }
    expect(sourceMatchesKeyword(source, 'Archives')).toBe(true)
  })
})

describe('domainMatchesKeyword', () => {
  const rows = [
    { domain: 'dorisdb.member.sea.restosuite.ai', name: 'report-cluster' },
    { domain: 'dorisdb.report.us.restosuite.ai', name: 'member' },
    { domain: 'dorisdb.report.eu.restosuite.ai', name: 'supply' },
    { domain: 'dorisdb.sea.restosuite.ai', name: 'dorisdb.report' },
  ]

  it('keeps only domains that contain the keyword', () => {
    const hit = rows.filter((row) => domainMatchesKeyword(row, 'report')).map((row) => row.domain)
    expect(hit).toEqual(['dorisdb.report.us.restosuite.ai', 'dorisdb.report.eu.restosuite.ai'])
  })
})

describe('domain option search', () => {
  const rows = [
    { domain: 'dorisdb.sea.restosuite.ai', name: 'report-cluster' },
    { domain: 'dorisdb.supply.sea.restosuite.ai', name: 'report-cluster' },
    { domain: 'dorisdb.us.restosuite.ai', name: 'report-cluster' },
    { domain: 'dorisdb.report.bj.restosuite.cn', name: 'supply' },
    { domain: 'dorisdb.report.pobeice.restosuite.cn', name: 'supply' },
    { domain: 'dorisdb.supply.pobeice.restosuite.cn', name: 'report-cluster' },
  ]

  it('keeps only domains that contain report when the instance name also contains it', () => {
    const opts = rows.map((row) => ({
      label: row.domain,
      search: domainOptionSearch(row),
    }))
    const hit = opts.filter((opt) => domainSelectFilter('report', opt)).map((opt) => opt.label)
    expect(hit).toEqual([
      'dorisdb.report.bj.restosuite.cn',
      'dorisdb.report.pobeice.restosuite.cn',
    ])
    expect(opts.map((opt) => opt.search)).toEqual(rows.map((row) => row.domain))
    expect(sourceSearchText(rows[0])).toContain('report-cluster')
  })

  it('reads the domain from the option data bag', () => {
    expect(domainSelectFilter('report', { data: { search: 'dorisdb.sea.restosuite.ai', label: 'report-cluster' } })).toBe(false)
    expect(domainSelectFilter('report', { data: { search: 'dorisdb.report.bj.restosuite.cn' } })).toBe(true)
    expect(domainSelectFilter('  ', { search: 'dorisdb.sea.restosuite.ai' })).toBe(true)
  })
})
