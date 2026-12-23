import { afterEach, describe, expect, it } from 'vitest'
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { readHistory, retainAssets } from './assetHistory.mjs'

const dirs = []
afterEach(() => {
  for (const dir of dirs.splice(0)) rmSync(dir, { recursive: true, force: true })
})

function build(id) {
  const dir = mkdtempSync(join(tmpdir(), 'keeplus-assets-'))
  dirs.push(dir)
  mkdirSync(join(dir, 'assets'))
  writeFileSync(join(dir, 'index.html'), `<script type="module" src="/assets/index-${id}.js"></script>`)
  writeFileSync(join(dir, 'assets', `index-${id}.js`), `import("./Tab-${id}.js")`)
  writeFileSync(join(dir, 'assets', `Tab-${id}.js`), id)
  return dir
}

describe('release asset history', () => {
  it('retains two previous distinct versions without replacing the new HTML', () => {
    let previous = []
    for (const id of ['aaaaaaaa', 'bbbbbbbb', 'cccccccc', 'cccccccc', 'dddddddd']) {
      const dir = build(id)
      retainAssets(dir, previous)
      previous = readHistory([dir])
      expect(readFileSync(join(dir, 'index.html'), 'utf8')).toContain('index-' + id)
    }
    expect(previous.map(v => v.version.entry)).toEqual(['index-dddddddd.js', 'index-cccccccc.js', 'index-bbbbbbbb.js'])
    expect(() => readFileSync(join(dirs[4], 'assets/Tab-aaaaaaaa.js'))).toThrow()
  })

  it('rejects missing dependencies, mutated files and conflicting hashes', () => {
    const dir = build('aaaaaaaa')
    const previous = readHistory([dir])
    const next = build('bbbbbbbb')
    writeFileSync(join(next, 'assets/Tab-aaaaaaaa.js'), 'different')
    expect(() => retainAssets(next, previous)).toThrow(/冲突/)
    retainAssets(dir, [])
    writeFileSync(join(dir, 'assets/Tab-aaaaaaaa.js'), 'corrupt')
    expect(() => readHistory([dir])).toThrow(/校验失败/)
    const broken = build('cccccccc')
    rmSync(join(broken, 'assets/Tab-cccccccc.js'))
    expect(() => readHistory([broken])).toThrow(/缺少依赖/)
  })
})
