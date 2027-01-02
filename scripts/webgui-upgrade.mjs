// Patch the bundled settings page after a frontend sync. Re-run with --check in CI.
// 同步前端后更新系统设置页面，可通过 --check 核对产物与缓存版本。
import fs from 'node:fs'
import {strict as assert} from 'node:assert'
import {createHash} from 'node:crypto'
import {fileURLToPath} from 'node:url'
import {brotliCompressSync, brotliDecompressSync, gzipSync, gunzipSync} from 'node:zlib'

const root = fileURLToPath(new URL('../frontend/', import.meta.url))
const check = process.argv.includes('--check')
const chunks = fs.readdirSync(root + 'assets').filter(f => /^system-settings-.*\.js$/.test(f))
assert.equal(chunks.length, 1, 'Expected one system settings chunk')
const path = '/assets/' + chunks[0]

// Runs inside the existing React module, reusing its auth, URL and i18n helpers.
// 在现有 React 模块内运行，复用原有鉴权、地址与翻译工具。
function useServerUpgrade(admin, page) {
  const {t: translate, i18n} = useTranslation()
  const language = i18n.language
  const [minimized, minimize] = s.useState(false)
  const [dismissed, dismiss] = s.useState(false)
  const [dialogOpen, setDialogOpen] = s.useState(false)
  const atCard = page === 'config' || page === 'dashboard'
  const floating = minimized || !atCard
  const background = s.useRef(floating)
  background.current = floating
  const labels = {
    'zh-CN': ['准备升级', '正在解压', '等待服务重启', '升级已取消', '升级失败', '正在重新连接', '未能确认新版本', '取消失败', '最小化'],
    'zh-TW': ['準備升級', '正在解壓縮', '等待服務重新啟動', '已取消升級', '升級失敗', '正在重新連線', '無法確認新版本', '取消失敗', '最小化'],
    en: ['Preparing upgrade', 'Extracting', 'Waiting for restart', 'Upgrade cancelled', 'Upgrade failed', 'Reconnecting', 'New version not confirmed', 'Cancellation failed', 'Minimize'],
    ja: ['更新の準備中', '展開中', '再起動を待っています', '更新をキャンセルしました', '更新に失敗しました', '再接続中', '新しいバージョンを確認できません', 'キャンセルに失敗しました', '最小化'],
    ko: ['업데이트 준비 중', '압축 해제 중', '다시 시작 대기 중', '업데이트 취소됨', '업데이트 실패', '다시 연결 중', '새 버전을 확인할 수 없음', '취소 실패', '최소화'],
    ru: ['Подготовка обновления', 'Распаковка', 'Ожидание перезапуска', 'Обновление отменено', 'Ошибка обновления', 'Переподключение', 'Новая версия не подтверждена', 'Ошибка отмены', 'Свернуть']
  }
  const [preparing, extracting, restarting, cancelled, failed, retry, mismatch, cancelError, minimizeLabel] =
    labels[language] || labels[language?.split('-')[0]] || labels.en
  const [snapshot, show] = s.useState(null)
  const action = s.useRef(null)
  const dialog = s.useRef(null)
  const active = phase => ['preparing', 'downloading', 'extracting', 'restarting'].includes(phase)

  s.useEffect(() => {
    if (!admin) return
    let closed = false, timer, request, last, pending = false
    function schedule() {
      clearTimeout(timer)
      if (closed) return
      if (typeof document !== 'undefined' && document.hidden && !active(last?.phase)) return
      timer = setTimeout(run, active(last?.phase) ? 750 : background.current ? 12000 : 3000)
    }
    function publish(next) {
      if (active(next.phase) && !active(last?.phase)) {
        dismiss(false)
        minimize(false)
      }
      if (active(last?.phase) && !active(next.phase)) next = {...next, observed: true}
      if (last?.observed && last.id === next.id) next = {...next, observed: true}
      if (next.cancelError === undefined && last?.cancelError && last.id && last.id === next.id && active(next.phase)) {
        next = {...next, cancelError: true}
      }
      last = next
      show(next)
    }
    async function run(command = 'status', id = '') {
      const token = localStorage.getItem('token')
      if (closed || !token || pending) return
      clearTimeout(timer)
      request?.abort()
      const controller = request = new AbortController()
      const poll = command === 'status'
      pending = !poll
      if (command === 'start') {
        dismiss(false)
        publish({phase: 'preparing'})
      }
      if (command === 'cancel') publish({...last, cancellable: false, cancelError: false})
      const endpoint = command === 'start' ? '?version=latest' :
        poll ? '/status' : '/cancel?id=' + encodeURIComponent(id)
      const timeout = setTimeout(() => controller.abort(), poll ? 6000 : 60000)
      try {
        const apiBase = String(n.API_URL || '').replace(/\/+$/, '')
        const response = await fetch(r(apiBase + '/api/admin/upgrade' + endpoint), {
          signal: controller.signal,
          method: command === 'cancel' ? 'POST' : 'GET',
          headers: l({token, includeContentType: false, includeDomain: false}),
          cache: 'no-store'
        })
        const result = await response.json().catch(() => ({}))
        if (closed || controller !== request) return
        const authFailed = response.status === 401 || response.status === 403 || result.code === 411 || (result.code >= 306 && result.code <= 315)
        if (authFailed) {
          if (command === 'start') publish({phase: 'failed'})
          closed = true
          return
        }
        const data = result.data
        const okCode = result.status !== false && result.code > 0 && result.code < 100
        if (!response.ok || !okCode || !data?.phase) {
          // A different admin may have started the upgrade or crossed the cancellation boundary.
          // 另一管理员可能已开始升级，或任务刚刚进入不可取消阶段。
          if (!poll && data?.id && active(data.phase)) {
            publish({...data, cancelError: command === 'cancel'})
            return
          }
          throw new Error('Upgrade request rejected')
        }
        // The old process remains healthy while downloading. Verify the running version.
        // 下载时旧进程仍可响应，只有新进程返回目标版本才能确认升级。
        if (data.phase === 'idle') {
          if (last?.version && active(last.phase)) {
            if (data.version?.replace(/^v/i, '') === last.version.replace(/^v/i, '')) {
              if (background.current) {
                publish({...last, phase: 'completed', retry: false, cancellable: false})
                return
              }
              closed = true
              window.location.reload()
              return
            }
            publish({phase: 'mismatch', version: last.version})
          }
        } else {
          publish(data)
        }
      } catch {
        if (closed || controller !== request) return
        if (command === 'start') publish({phase: 'failed'})
        else if (command === 'cancel') publish({...last, cancelError: true})
        else if (active(last?.phase)) publish({...last, retry: true, cancellable: false})
      } finally {
        clearTimeout(timeout)
        if (!closed && controller === request) {
          pending = false
          schedule()
        }
      }
    }
    const onVisibility = () => {
      if (typeof document !== 'undefined' && !document.hidden && !closed && !pending) void run()
    }
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onVisibility)
    action.current = run
    void run()
    return () => {
      closed = true
      action.current = null
      clearTimeout(timer)
      request?.abort()
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [admin])

  const busy = active(snapshot?.phase)
  const start = () => action.current?.('start')
  if (!admin || !snapshot) return {start, busy: false, panel: null}
  const {phase, version, downloaded, total, cancellable, id} = snapshot
  const title = snapshot.retry ? retry : ({
    preparing, extracting, restarting, cancelled, failed, mismatch,
    completed: translate("ui.common.success"),
    downloading: translate('ui.common.downloading'), current: translate('ui.system.alreadyLatest')
  })[phase]
  const bytes = size => size < 1024 ? size + ' B' : size < 1048576 ?
    (size / 1024).toFixed(1) + ' KiB' : (size / 1048576).toFixed(1) + ' MiB'
  const progress = phase === 'downloading' && !snapshot.retry
  const detail = progress && (total > 0 ?
    Math.min(100, Math.floor(100 * downloaded / total)) + '% · ' + bytes(downloaded) + ' / ' + bytes(total) :
    bytes(downloaded))
  const cancel = busy && cancellable && id && t.jsx(c, {type: 'button', variant: 'outline', size: 'sm',
    onClick: () => { void action.current?.('cancel', id) }, children: translate('ui.common.cancel')})
  const error = snapshot.cancelError && t.jsx('span', {role: 'alert', className: 'text-destructive', children: cancelError})
  const makeHeading = live => t.jsx('span', {role: live ? 'status' : undefined, className: phase === 'failed' || phase === 'mismatch' ? 'text-destructive' : 'font-medium',
    children: title + (version ? ' · ' + version : '')})
  const meter = { 'aria-label': title, max: total > 0 ? total : 1,
    value: progress && total > 0 ? Math.min(total, downloaded) : undefined }
  const summary = detail && t.jsx('div', {className: 'text-xs text-muted-foreground font-mono', children: detail})
  const refresh = phase === 'completed' && t.jsx(c, {size: 'sm', type: 'button',
    onClick: () => window.location.reload(), children: translate('ui.common.refresh')})
  const panel = !floating && !dismissed && t.jsxs('section', {className: 'rounded-xl border border-border bg-muted/50 p-3 space-y-2', children: [
    t.jsxs('div', {className: 'flex flex-wrap items-center justify-between gap-2', children: [
      makeHeading(true),
      t.jsxs('div', {className: 'flex gap-2', children: [
        busy && t.jsx(c, {type: 'button', variant: 'ghost', size: 'sm', onClick: () => minimize(true), children: minimizeLabel}),
        cancel, refresh,
        !busy && t.jsx(c, {type: 'button', variant: 'ghost', size: 'sm', onClick: () => dismiss(true), children: translate('ui.common.close')})
      ]})
    ]}),
    progress && t.jsx('progress', {...meter, className: 'w-full fns-upgrade-line'}), summary, error
  ]})
  const percent = meter.value === undefined ? 25 : Math.min(100, 100 * meter.value / meter.max)
  const notification = t.jsxs('aside', {
    'aria-label': translate('ui.system.upgrade'), className: 'fns-upgrade-float bg-card text-card-foreground border border-border rounded-xl shadow-lg text-sm',
    children: [
      busy && t.jsxs('span', {className: 'fns-upgrade-ring text-xs', children: [
        t.jsx('progress', {...meter, style: {'--fill': percent + '%'}}),
        t.jsx('span', {'aria-hidden': true})
      ]}),
      t.jsxs('div', {className: 'flex-1 min-w-0', children: [
        t.jsx('div', {className: 'text-xs text-muted-foreground', children: translate('ui.system.upgrade')}),
        makeHeading(!dialogOpen), summary, error
      ]}),
      t.jsxs('div', {className: 'flex gap-1', children: [
        busy && t.jsx(c, {type: 'button', variant: 'ghost', size: 'sm', children: language === 'zh-CN' ? '恢复弹窗' : language === 'zh-TW' ? '還原視窗' : translate('ui.common.restore'),
          'aria-haspopup': 'dialog', onClick: () => { setDialogOpen(true); dialog.current?.showModal() }}),
        cancel, refresh,
        !busy && t.jsx(c, {type: 'button', variant: 'ghost', size: 'sm',
          onClick: () => dismiss(true), children: translate('ui.common.close')})
      ]})
    ]})
  // Keep the invoking button mounted so closing the native dialog returns focus to it.
  // 保留原通知按钮，让浏览器在关闭弹窗后恢复焦点。
  const notice = floating && !dismissed && (busy || snapshot.observed) && t.jsxs(t.Fragment, {children: [
    notification,
    t.jsxs('dialog', {ref: dialog, 'aria-labelledby': 'fns-upgrade-title',
      onClose: () => setDialogOpen(false),
      className: 'fns-upgrade-dialog bg-card text-card-foreground rounded-xl border border-border shadow-lg', children: [
        t.jsx('h1', {id: 'fns-upgrade-title', className: 'text-lg font-bold', children: translate('ui.system.upgrade')}),
        makeHeading(dialogOpen),
        busy && t.jsx('progress', {...meter, className: 'w-full fns-upgrade-line'}),
        summary, error,
        t.jsxs('form', {method: 'dialog', className: 'flex flex-wrap justify-end gap-2', children: [
          t.jsx(c, {type: 'submit', autoFocus: true, variant: 'ghost', size: 'sm',
            children: busy ? minimizeLabel : translate('ui.common.close')}),
          cancel, refresh
        ]})
      ]})
  ]})
  return {start, busy, panel, notice}
}

// Capture ?quickAuth=obsidian before login redirects clear the URL, and inject global modal responsive fixes.
const QUICK_AUTH_STORAGE_KEY = 'fns_quick_auth_obsidian'

function bootstrapWebGUIEnhancements() {
  if (typeof window === 'undefined' || typeof document === 'undefined') return
  if (!document.getElementById('fns-webgui-modal-polish')) {
    const style = document.createElement('style')
    style.id = 'fns-webgui-modal-polish'
    style.textContent = modalPolishCSS
    document.head.appendChild(style)
  }
  try {
    const url = new URL(window.location.href)
    if (url.searchParams.get('quickAuth') === 'obsidian') {
      const payload = {
        clientName: (url.searchParams.get('clientName') || 'Obsidian').slice(0, 64),
        vault: (url.searchParams.get('vault') || '').slice(0, 128),
        ts: Date.now()
      }
      window.sessionStorage.setItem(QUICK_AUTH_STORAGE_KEY, JSON.stringify(payload))
      url.searchParams.delete('quickAuth')
      url.searchParams.delete('clientName')
      url.searchParams.delete('vault')
      window.history.replaceState({}, '', url.pathname + url.search + url.hash)
    }
  } catch {
    // Ignore malformed URL or restricted storage
  }
}

function QuickAuthHost() {
  const {i18n} = useTranslation()
  const zh = String(i18n?.language || '').startsWith('zh')
  const [req, setReq] = s.useState(() => {
    try {
      const raw = typeof window !== 'undefined' ? window.sessionStorage.getItem(QUICK_AUTH_STORAGE_KEY) : null
      if (!raw) return null
      const parsed = JSON.parse(raw)
      if (!parsed || Date.now() - Number(parsed.ts || 0) > 15 * 60 * 1000) {
        window.sessionStorage.removeItem(QUICK_AUTH_STORAGE_KEY)
        return null
      }
      return parsed
    } catch {
      return null
    }
  })
  const [busy, setBusy] = s.useState(false)
  const [issued, setIssued] = s.useState(null)
  const [errMsg, setErrMsg] = s.useState('')
  const dialogRef = s.useRef(null)

  s.useEffect(() => {
    if (req && dialogRef.current && !dialogRef.current.open) {
      try { dialogRef.current.showModal() } catch {}
    }
  }, [req])

  if (!req) return null
  const apiBase = String(n.API_URL || window.location.origin || '').replace(/\/+$/, '')
  const clearAndClose = () => {
    try { window.sessionStorage.removeItem(QUICK_AUTH_STORAGE_KEY) } catch {}
    try { dialogRef.current?.close() } catch {}
    setReq(null)
  }
  const ssoLink = issued
    ? 'obsidian://fast-note-sync/sso?pushApi=' + encodeURIComponent(apiBase) +
      '&pushApiToken=' + encodeURIComponent(issued) +
      (req.vault ? '&pushVault=' + encodeURIComponent(req.vault) : '')
    : ''

  const authorize = async () => {
    const token = localStorage.getItem('token')
    if (!token || busy) return
    setBusy(true)
    setErrMsg('')
    try {
      const resp = await fetch(r(apiBase + '/api/token'), {
        method: 'POST',
        headers: l({token, includeContentType: true, includeDomain: false}),
        body: JSON.stringify({
          clientType: req.clientName || 'Obsidian',
          protocol: 'rest,ws',
          client: 'ObsidianPlugin',
          function: '*',
          expiredDays: 365
        })
      })
      const json = await resp.json().catch(() => ({}))
      const newToken = json?.data?.token
      if (!resp.ok || json.status === false || !newToken) {
        throw new Error(json?.message || 'Failed')
      }
      setIssued(newToken)
      try { window.sessionStorage.removeItem(QUICK_AUTH_STORAGE_KEY) } catch {}
      const deepLink = 'obsidian://fast-note-sync/sso?pushApi=' + encodeURIComponent(apiBase) +
        '&pushApiToken=' + encodeURIComponent(newToken) +
        (req.vault ? '&pushVault=' + encodeURIComponent(req.vault) : '')
      window.location.href = deepLink
    } catch (e) {
      setErrMsg(e?.message || (zh ? '生成令牌失败，请重试' : 'Failed to issue token'))
    } finally {
      setBusy(false)
    }
  }

  return t.jsxs('dialog', {
    ref: dialogRef,
    'aria-labelledby': 'fns-quick-auth-title',
    onClose: () => clearAndClose(),
    className: 'fns-upgrade-dialog fns-quick-auth-dialog bg-card text-card-foreground rounded-xl border border-border shadow-lg',
    children: [
      t.jsx('h1', {id: 'fns-quick-auth-title', className: 'text-lg font-bold', children: zh ? '快捷授权 Obsidian 设备' : 'Authorize Obsidian Device'}),
      t.jsx('p', {className: 'text-sm text-muted-foreground', children: zh
        ? `将为设备「${req.clientName || 'Obsidian'}」生成专用同步令牌${req.vault ? `（目标库：${req.vault}）` : ''}并自动跳回 Obsidian。`
        : `Issue a dedicated sync token for "${req.clientName || 'Obsidian'}"${req.vault ? ` (vault: ${req.vault})` : ''} and return to Obsidian.`}),
      errMsg && t.jsx('div', {role: 'alert', className: 'text-sm text-destructive', children: errMsg}),
      issued
        ? t.jsxs('div', {className: 'space-y-3', children: [
            t.jsx('p', {className: 'text-sm text-emerald-500 font-medium', children: zh ? '令牌已生成！如未自动跳转，请点击下方按钮：' : 'Token issued! Tap below if Obsidian did not open automatically:'}),
            t.jsxs('div', {className: 'flex flex-wrap gap-2 justify-end', children: [
              t.jsx(c, {type: 'button', size: 'sm', onClick: () => { window.location.href = ssoLink }, children: zh ? '立即跳回 Obsidian' : 'Open Obsidian'}),
              t.jsx(c, {type: 'button', variant: 'outline', size: 'sm', onClick: () => { navigator.clipboard?.writeText(issued) }, children: zh ? '复制令牌' : 'Copy token'}),
              t.jsx(c, {type: 'button', variant: 'ghost', size: 'sm', onClick: clearAndClose, children: zh ? '关闭' : 'Close'})
            ]})
          ]})
        : t.jsxs('div', {className: 'flex flex-wrap gap-2 justify-end', children: [
            t.jsx(c, {type: 'button', variant: 'ghost', size: 'sm', disabled: busy, onClick: clearAndClose, children: zh ? '取消' : 'Cancel'}),
            t.jsx(c, {type: 'button', size: 'sm', disabled: busy, autoFocus: true, onClick: authorize, children: busy ? (zh ? '正在授权…' : 'Authorizing…') : (zh ? '确认授权并跳回 Obsidian' : 'Authorize & Return')})
          ]})
    ]
  })
}

// The task outlives the version card while switching pages, but never outlives logout.
// 版本卡片卸载后继续跟踪任务，退出登录时中止轮询。
function UpgradeHost({admin, page, children}) {
  const upgrade = useServerUpgrade(admin, page)
  return t.jsxs(UpgradeContext.Provider, {value: upgrade, children: [t.jsx('style', {children: ringCSS}), children, upgrade.notice, t.jsx(QuickAuthHost, {})]})
}

const css = `
@property --fns-sheen-x {
  syntax: "<percentage>";
  inherits: true;
  initial-value: -16%;
}

@keyframes fns-bar-sweep {
  0% { --fns-sheen-x: -16%; }
  20%, 100% { --fns-sheen-x: 116%; }
}

.fns-upgrade-line[value] {
  appearance: none;
  height: 8px;
  border: 0;
  border-radius: 8px;
  overflow: clip;
  background: var(--border);
}

.fns-upgrade-line[value]::-webkit-progress-bar {
  background: transparent;
}

.fns-upgrade-line[value]::-webkit-progress-value {
  border-radius: inherit;
  background-color: #3478df;
}

.fns-upgrade-line[value]::-moz-progress-bar {
  border-radius: inherit;
  background-color: #3478df;
}

@media (prefers-reduced-motion: no-preference) and (forced-colors: none) {
  .fns-upgrade-line[value] {
    --fns-bar-highlight: linear-gradient(
      90deg,
      transparent calc(var(--fns-sheen-x) - 16%),
      rgb(255 255 255 / 85%) var(--fns-sheen-x),
      transparent calc(var(--fns-sheen-x) + 16%)
    );

    animation: fns-bar-sweep 1s linear infinite;
  }

  .fns-upgrade-line[value]::-webkit-progress-value {
    background-image: var(--fns-bar-highlight);
  }

  .fns-upgrade-line[value]::-moz-progress-bar {
    background-image: var(--fns-bar-highlight);
  }
}

.fns-upgrade-dialog {
  margin: auto; padding: 1.25rem; inline-size: min(26rem, calc(100% - 1.5rem));
  max-block-size: calc(100dvh - 2rem); overflow-y: auto; overflow-wrap: anywhere;
}
.fns-upgrade-dialog:modal { display: grid; gap: .8rem; overscroll-behavior: contain; }
.fns-upgrade-dialog::backdrop { background: rgb(0 0 0 / 45%); overflow: hidden; overscroll-behavior: contain; }
.fns-upgrade-float:has(+ .fns-upgrade-dialog:modal) { opacity: 0; }
.fns-upgrade-float {
  position: fixed; z-index: 60; inset-inline-end: 1rem; bottom: max(1rem, env(safe-area-inset-bottom));
  display: flex; align-items: center; flex-wrap: wrap; gap: .65rem; padding: .8rem;
  inline-size: min(26rem, calc(100% - 1.5rem)); overflow-wrap: anywhere;
}
.fns-upgrade-float > div:first-of-type { min-width: min(10rem, 100%); }
.fns-upgrade-float > div:last-child { margin-inline-start: auto; }
.fns-upgrade-ring { position: relative; display: grid; align-self: flex-start; place-items: center; block-size: 1lh; color: var(--primary); }
.fns-upgrade-ring progress {
  appearance: none; width: 1rem; height: 1rem; border-radius: 50%; color: inherit;
  border: 2px solid transparent; background-origin: border-box; background-clip: border-area;
  background-image: conic-gradient(currentColor var(--fill), color-mix(in srgb, currentColor 20%, transparent) 0);
}
.fns-upgrade-ring progress::-webkit-progress-bar { display:none; }
.fns-upgrade-ring progress::-moz-progress-bar { background: transparent; }
.fns-upgrade-ring span { position: absolute; width: 4px; height: 4px; background: currentColor; border-radius: 50%; }
@supports not (background-clip: border-area) {
  .fns-upgrade-ring progress { border: 0; mask-image: radial-gradient(circle closest-side, transparent 70%, black 75%); }
}
@media (prefers-reduced-motion: no-preference) {
  .fns-upgrade-ring progress:indeterminate { animation: fns-upgrade-spin 1s linear infinite; }
  .fns-upgrade-ring span { animation: fns-upgrade-pulse .7s ease-in-out infinite alternate; }
}
@media (forced-colors: active) {
  .fns-upgrade-ring progress { forced-color-adjust: none; background-image: conic-gradient(CanvasText var(--fill),Canvas 0); }
}
@keyframes fns-upgrade-spin { to { transform: rotate(1turn); } }
@keyframes fns-upgrade-pulse { from { opacity: .4; transform: scale(.8); } to { opacity: 1; } }
`

const modalPolishCSS = `
/* Fix Tailwind v4 double-translate open/close jump and mobile viewport overflow on Radix modals */
[role="dialog"][data-state].fixed,
[role="alertdialog"][data-state].fixed {
  --tw-enter-translate-x: 0px !important;
  --tw-enter-translate-y: -8px !important;
  --tw-exit-translate-x: 0px !important;
  --tw-exit-translate-y: -8px !important;
  box-sizing: border-box;
  max-inline-size: calc(100% - 1.5rem);
  max-block-size: calc(100dvh - 2rem);
  overflow-y: auto;
  overscroll-behavior: contain;
}
[role="dialog"][data-state].fixed > *,
[role="alertdialog"][data-state].fixed > * {
  min-inline-size: 0;
}
@media (max-width: 640px) {
  [role="dialog"][data-state].fixed,
  [role="alertdialog"][data-state].fixed {
    inline-size: calc(100% - 1.5rem);
    max-inline-size: calc(100% - 1.5rem);
    max-block-size: calc(100dvh - 1.5rem - env(safe-area-inset-top, 0px) - env(safe-area-inset-bottom, 0px));
    padding: 1rem;
    border-radius: 0.875rem;
  }
  .fns-upgrade-dialog {
    padding: 1rem;
  }
}
`

let source = fs.readFileSync(root + path, 'utf8')
function replaceOnce(before, after) {
  assert.equal(source.split(before).length, 2, 'WebGUI structure changed at: ' + before.slice(0, 80))
  source = source.replace(before, () => after)
}
if (!source.includes('upgrade.panel,')) {
  replaceOnce('[y,b]=s.useState(!1),w=s.useRef(null),k=s.useRef(!1)', 'upgrade=s.useContext(UpgradeContext),y=upgrade.busy')
  replaceOnce('s.useEffect(()=>()=>{k.current=!0,null!==w.current&&window.clearTimeout(w.current)},[]);', '')
  const start = source.indexOf('()=>(async()=>{const e=localStorage.getItem("token");if(e){k.current=')
  const end = source.indexOf(',t.jsxs("div",{className:"space-y-4 pt-2"', start)
  assert.ok(start !== -1 && end > start && source.slice(start, end).includes('/api/admin/upgrade?version=latest'))
  replaceOnce(source.slice(start, end), 'upgrade.start')
  const anchor = 'v||(null==p?void 0:p.versionIsNew)?t.jsx("div",{className:"rounded-xl p-4 "'
  replaceOnce(anchor, 'upgrade.panel,' + anchor)
  source += '\nimport {UpgradeContext} from "./fns-upgrade.js";\n'
}
for (const marker of ['upgrade.start', 'upgrade.panel', 'upgrade=s.useContext(UpgradeContext)']) {
  assert.ok(source.includes(marker), 'Missing settings integration: ' + marker)
}

const mainPath = '/assets/' + source.match(/from"\.\/(main-[^"]+\.js)"/)[1]
const theme = source.match(/from"\.\/(theme-switcher-[^"]+\.js)"/)[1]
let main = fs.readFileSync(root + mainPath, 'utf8')
const anchor = 'return a.jsxs(a.Fragment,{children:[a.jsxs(In,{isAdmin:A,onLogout:K,'
const replacement = 'return a.jsxs(UpgradeHost,{admin:A,page:p,children:[a.jsxs(In,{isAdmin:A,onLogout:K,'
if (!main.includes(replacement)) {
  assert.equal(main.split(anchor).length, 2, 'Unexpected WebGUI shell')
  main = main.replace(anchor, replacement) + '\nimport {UpgradeHost} from "./fns-upgrade.js";\n'
}
const module = `import {r as s,j as t,m as useTranslation,B as c,o as r,n,p as l} from "./${theme}"
export const UpgradeContext = s.createContext(null)
const ringCSS = ${JSON.stringify(css)}
const modalPolishCSS = ${JSON.stringify(modalPolishCSS)}
const QUICK_AUTH_STORAGE_KEY = ${JSON.stringify(QUICK_AUTH_STORAGE_KEY)}
${bootstrapWebGUIEnhancements}
bootstrapWebGUIEnhancements()
${QuickAuthHost}
${useServerUpgrade}
export ${UpgradeHost}
`
const files = new Map([[path, source], [mainPath, main], ['/assets/fns-upgrade.js', module]])
const index = fs.readFileSync(root + '/index.html', 'utf8')
const map = /<script type="importmap" id="sync-directions">(.*?)<\/script>/
const manifest = JSON.parse(index.match(map)[1])
for (const [name, text] of files) {
  manifest.imports[name] = name + '?v=' + createHash('sha256').update(text).digest('hex').slice(0, 12)
}
const next = index.replace(map, () => '<script type="importmap" id="sync-directions">' + JSON.stringify(manifest) + '</script>')
  .replace(/src="\/assets\/main-[^"]+\.js(?:\?v=[a-z0-9]+)?"/, 'src="' + manifest.imports[mainPath] + '"')
assert.ok(next.includes('src="' + manifest.imports[mainPath] + '"'))
files.set('/index.html', next)
for (const [name, text] of files) {
  const file = root + name
  if (!check) {
    fs.writeFileSync(file, text)
    fs.writeFileSync(file + '.br', brotliCompressSync(text))
    fs.writeFileSync(file + '.gz', gzipSync(text, {level: 9}))
  }
  assert.equal(fs.readFileSync(file, 'utf8'), text, name)
  assert.equal(brotliDecompressSync(fs.readFileSync(file + '.br')).toString(), text, name)
  assert.equal(gunzipSync(fs.readFileSync(file + '.gz')).toString(), text, name)
}
console.log('WebGUI upgrade progress ' + (check ? 'verified' : 'patched'))
