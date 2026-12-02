import { describe, expect, it } from 'vitest'
import { domainMatchesKeyword, keywordIncludes, sourceMatchesKeyword } from './keywordMatch'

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
