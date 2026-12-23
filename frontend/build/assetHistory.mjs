import { createHash } from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'

const manifest = 'asset-history.json'
const hashed = /^[\w.-]+-[\w-]{8}\.[a-z0-9]+$/i
const digest = data => createHash('sha256').update(data).digest('hex')

// 一个版本只记录它自己生成的文件，避免上次保留的文件随每次构建不断累积。
function inventory(dir) {
  const assets = path.join(dir, 'assets')
  const files = {}
  for (const name of fs.readdirSync(assets).sort()) {
    if (hashed.test(name)) files[name] = digest(fs.readFileSync(path.join(assets, name)))
  }
  const html = fs.readFileSync(path.join(dir, 'index.html'), 'utf8')
  const entry = html.match(/<script\b[^>]*\bsrc=["']\/assets\/(index-[\w-]+\.js)["']/)?.[1]
  if (!entry || !files[entry]) throw new Error('缺少前端入口 ' + dir)
  return { entry, files }
}

function validate(files) {
  for (const [name, data] of files) {
    if (!name.endsWith('.js')) continue
    for (const match of data.toString().matchAll(/["'](?:\/?assets\/|\.\/)([\w.-]+-[\w-]{8}\.(?:js|css))["']/g)) {
      if (!files.has(match[1])) throw new Error(name + ' 缺少依赖 ' + match[1])
    }
  }
}

function snapshot(dir, version) {
  const data = new Map()
  for (const [name, expected] of Object.entries(version.files)) {
    if (!hashed.test(name)) throw new Error('无效的静态资源名 ' + name)
    const file = path.join(dir, 'assets', name)
    if (!fs.lstatSync(file).isFile()) throw new Error('无效的静态资源 ' + file)
    const bytes = fs.readFileSync(file)
    if (digest(bytes) !== expected) throw new Error('静态资源校验失败 ' + file)
    data.set(name, bytes)
  }
  if (!data.has(version.entry)) throw new Error('历史版本缺少入口 ' + version.entry)
  validate(data)
  return { version, data }
}

export function readHistory(dirs) {
  const previous = new Map()
  for (const dir of dirs) {
    const metadata = path.join(dir, manifest)
    const versions = fs.existsSync(metadata) ? JSON.parse(fs.readFileSync(metadata, 'utf8')) : [inventory(dir)]
    if (!Array.isArray(versions) || !versions.length) throw new Error('无效的版本清单 ' + metadata)
    for (const version of versions) {
      if (!previous.has(version.entry)) previous.set(version.entry, snapshot(dir, version))
      if (previous.size === 3) return [...previous.values()]
    }
  }
  return [...previous.values()]
}

export function retainAssets(dir, previous) {
  const current = inventory(dir)
  const { data } = snapshot(dir, current)
  const versions = [current]
  for (const old of previous) {
    if (old.version.entry === current.entry) continue
    for (const [name, bytes] of old.data) {
      if (data.has(name)) {
        if (!data.get(name).equals(bytes)) throw new Error('同名分包内容冲突 ' + name)
        continue
      }
      fs.writeFileSync(path.join(dir, 'assets', name), bytes, { flag: 'wx' })
      data.set(name, bytes)
    }
    versions.push(old.version)
    if (versions.length === 3) break
  }
  fs.writeFileSync(path.join(dir, manifest), JSON.stringify(versions))
  return versions.map(v => v.entry)
}

// 在 Vite 清空 outDir 前读取上次产物；干净构建机通过环境变量接入上次发布的 dist。
export function assetHistory() {
  let dir, previous
  return {
    name: 'keeplus-asset-history',
    apply: 'build',
    configResolved(config) {
      dir = path.resolve(config.root, config.build.outDir)
    },
    buildStart() {
      const sources = process.env.KEEPPLUS_PREVIOUS_DIST?.split(path.delimiter).filter(Boolean)
      previous = readHistory(sources?.length ? sources : fs.existsSync(path.join(dir, 'index.html')) ? [dir] : [])
    },
    writeBundle: {
      order: 'post',
      sequential: true,
      handler() {
        const entries = retainAssets(dir, previous)
        this.info('已校验前端版本 ' + entries.join(', '))
        previous = []
      },
    },
  }
}
