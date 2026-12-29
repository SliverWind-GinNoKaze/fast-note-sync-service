// The upstream WebGUI ships only compiled chunks. Reapply after replacing frontend/.
// Run with --check to verify translations, cache keys and compressed variants.
import fs from 'node:fs'
import {createHash} from 'node:crypto'
import {brotliCompressSync, brotliDecompressSync, gzipSync, gunzipSync} from 'node:zlib'
import {strict as assert} from 'node:assert'
import {fileURLToPath} from 'node:url'

const root = fileURLToPath(new URL('../frontend/', import.meta.url))
const check = process.argv.includes('--check')
const assets = fs.readdirSync(root + 'assets')
const files = new Map()
const imports = {}
function updateChunk(prefix, transform) {
  const matches = assets.filter(f => f.startsWith(prefix + '-') && f.endsWith('.js'))
  let asset = matches.length === 1 ? matches[0] : null
  if (!asset && matches.length > 1) {
    const dictionaries = matches.filter(f => fs.readFileSync(root + '/assets/' + f, 'utf8').includes('ui.common.title'))
    if (dictionaries.length === 1) asset = dictionaries[0]
  }
  assert.ok(asset, prefix + ' matched ' + matches.length + ' chunks: ' + matches.join(','))
  const path = '/assets/' + asset
  const content = transform(fs.readFileSync(root + path, 'utf8'))
  files.set(path, content)
  imports[path] = path + '?v=' + createHash('sha256').update(content).digest('hex').slice(0, 12)
}

const labels = {
  'zh-CN': ['单向拉取', '单向推送', '发起同步', '已请求'],
  'zh-TW': ['單向拉取', '單向推送', '發起同步', '已請求'],
  en: ['Pull only', 'Push only', 'Request sync', 'Requested'],
  ja: ['プルのみ', 'プッシュのみ', '同期を要求', '要求済み'],
  ko: ['가져오기만', '보내기만', '동기화 요청', '요청됨'],
  ru: ['Только загрузка', 'Только отправка', 'Запрос синхронизации', 'Запрошено']
}
for (const [locale, values] of Object.entries(labels)) {
  updateChunk(locale, source => {
    const keys = ['type.pull', 'type.push', 'action.sync_start', 'statusRequested']
    const entries = keys.map((k, i) => JSON.stringify('ui.syncLog.' + k) + ':' + JSON.stringify(values[i])).join(',')
    if (source.includes(entries)) return source
    const anchor = '"ui.syncLog.type.note":'
    assert.ok(source.includes(anchor) && !source.includes('"ui.syncLog.type.pull"'), locale)
    return source.replace(anchor, entries + ',' + anchor)
  })
}

updateChunk('sync-log-manager', source => {
  function replaceOnce(from, to) {
    assert.equal(source.split(from).length, 2, 'Unexpected WebGUI structure: ' + from)
    source = source.replace(from, to)
  }
  if (!source.includes('ui.syncLog.statusRequested')) {
    for (const [group, anchor, choices] of [
      ['type', 'note', ['pull', 'push']], ['action', 'create', ['sync_start']]
    ]) {
      const start = 'i.jsx(b,{value:"' + anchor + '",'
      const options = choices.map(value => 'i.jsx(b,{value:"' + value +
        '",className:"rounded-lg",children:d("ui.syncLog.' + group + '.' + value + '")}),').join('')
      replaceOnce(start, options + start)
    }
    replaceOnce('folder:"#1E88E5"', 'folder:"#1E88E5",pull:"#0369a1",push:"#6d28d9"')
    replaceOnce('children:e.path.split("/").pop()', 'children:"sync_start"===e.action?"—":e.path.split("/").pop()')
    replaceOnce('children:j(e.size)', 'children:"sync_start"===e.action?"—":j(e.size)')
    replaceOnce('(r=e.status,1===r?', '(r=e.status,1===r&&"sync_start"===e.action?i.jsx(z,{variant:"outline",children:g("ui.syncLog.statusRequested")}):1===r?')
    replaceOnce('overflow-x-auto",children:i.jsxs(y,', 'overflow-x-auto",tabIndex:0,role:"region","aria-label":g("ui.syncLog.title"),children:i.jsxs(y,')
    source = source.replaceAll('i.jsx(S,{className:', 'i.jsx(S,{scope:"col",className:')
  }
  for (const key of ['type.pull','type.push','action.sync_start','statusRequested']) assert.ok(source.includes('ui.syncLog.' + key))
  return source
})

// The service caches hashed assets for a year. Redirect imports before module preload.
const index = fs.readFileSync(root + '/index.html', 'utf8')
const marker = '<script type="module"'
const mapPattern = /<script type="importmap" id="sync-directions">(.*?)<\/script>\s*/
const existing = index.match(mapPattern)
const merged = existing ? JSON.parse(existing[1]).imports ?? {} : {}
Object.assign(merged, imports)
const map = '<script type="importmap" id="sync-directions">' + JSON.stringify({imports: merged}) + '</script>'
assert.ok(index.includes(marker))
files.set('/index.html', existing
  ? index.replace(mapPattern, map + '\n  ')
  : index.replace(marker, map + '\n  ' + marker))
for (const [path, text] of files) {
  const file = root + path
  if (!check) {
    fs.writeFileSync(file, text)
    fs.writeFileSync(file + '.br', brotliCompressSync(text))
    fs.writeFileSync(file + '.gz', gzipSync(text, {level:9}))
  }
  assert.equal(fs.readFileSync(file, 'utf8'), text, path)
  assert.equal(brotliDecompressSync(fs.readFileSync(file+'.br')).toString(), text, path)
  assert.equal(gunzipSync(fs.readFileSync(file+'.gz')).toString(), text, path)
}
