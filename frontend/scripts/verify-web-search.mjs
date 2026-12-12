#!/usr/bin/env node
// verify-web-search.mjs — drive the chat-search feature in a REAL running
// c0wrk instance through its web-access sidecar (ADR-101), from headless
// Chromium over the DevTools protocol.
//
// What it does:
//   1. Reads the per-launch access token from the instance's config.yaml
//      (web_access.token). The token is used for the single POST /api/login
//      and is NEVER printed or written anywhere.
//   2. Launches Chromium (headless, --ignore-certificate-errors for the
//      sidecar's self-signed pair, throwaway profile) and connects over
//      the CDP WebSocket (Node's native WebSocket — zero npm deps). The
//      binary comes from CHROMIUM_BIN when set, /usr/bin/chromium otherwise.
//   3. Opens the sidecar URL, logs in, waits for the SPA to boot and the
//      transcript of the boot-default session to render.
//   4. Picks a search term from the LONGEST rendered transcript block (the
//      repro condition for "huge block highlighted, match invisible") unless
//      --term is given, switches the input area to Search mode, runs the
//      search and steps through matches with next/prev.
//   5. After every step records geometry: the active inline <mark> rect vs
//      the viewport, the active row rect, the transcript scrollTop — plus a
//      screenshot per step — into the output directory.
//
// Safety: search + scroll are pure frontend operations (searchStore state
// and DOM). The driver performs read RPCs at most implicitly (the app's own
// boot) and never sends messages or mutates user data.
//
// Usage:
//   node frontend/scripts/verify-web-search.mjs \
//     --url <sidecar-base-url> [--config ~/.c0wrk/config.yaml] \
//     [--term "слово"] [--steps 6] [--out /tmp/dir] [--width 1600 --height 1000]
//
// --url is REQUIRED: the sidecar has no fixed default address (its bind
// defaults to loopback and its port to auto), so a hardcoded default here
// would point at some machine's private LAN. Read the live base URL from the
// running app (Settings → Web Access) or your config.
//
// Output: <out>/report.json, <out>/step-NN.png, <out>/baseline.png and a
// human-readable summary on stdout.
//
// Prerequisites, phase list and the exit-code gating criteria are documented
// in specs/domains/frontend/chat-search.md («Verifying against a running
// app (CDP rig)»).

import { spawn } from 'node:child_process'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { parseArgs } from 'node:util'

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

// --- CLI ----------------------------------------------------------------------

const { values: args } = parseArgs({
  options: {
    url: { type: 'string' },
    config: { type: 'string', default: path.join(os.homedir(), '.c0wrk', 'config.yaml') },
    term: { type: 'string' },
    'header-term': { type: 'string', default: 'tsx' },
    steps: { type: 'string', default: '6' },
    out: { type: 'string' },
    width: { type: 'string', default: '1600' },
    height: { type: 'string', default: '1000' },
  },
})

// No default URL: the sidecar's bind/port are operator configuration
// (loopback + auto port by default), so a baked-in default would be some
// private LAN address (exactly what this rig must not ship).
if (!args.url) {
  console.error('error: --url <base-url> is required — the web-access sidecar has no fixed default address (bind defaults to 127.0.0.1, port to auto). Read the live URL from the running app (Settings → Web Access).')
  process.exit(2)
}

const BASE_URL = args.url.replace(/\/+$/, '')
const MAX_STEPS = Math.max(1, parseInt(args.steps, 10) || 6)
const outDir = args.out || path.join(os.tmpdir(), `c0wrk-verify-${new Date().toISOString().replace(/[:.]/g, '-')}`)
mkdirSync(outDir, { recursive: true })

// --- token (read locally, never logged) ---------------------------------------

function readWebAccessToken(configPath) {
  const lines = readFileSync(configPath, 'utf8').split(/\r?\n/)
  let inSection = false
  for (const line of lines) {
    if (/^web_access:/.test(line)) {
      inSection = true
      continue
    }
    if (inSection && /^[^\s#]/.test(line)) break // next top-level key
    if (inSection) {
      const m = line.match(/^\s+token:\s*(.+?)\s*$/)
      if (m) {
        let v = m[1]
        if ((v.startsWith('"') && v.endsWith('"')) || (v.startsWith("'") && v.endsWith("'"))) v = v.slice(1, -1)
        if (v) return v
      }
    }
  }
  throw new Error(`web_access.token not found (or empty) in ${configPath}`)
}

// --- chromium -----------------------------------------------------------------

// CHROMIUM_BIN overrides the hard-coded Linux default (Nix/macOS/WSL installs
// keep the binary elsewhere); unset keeps the documented /usr/bin/chromium.
const CHROMIUM_BIN = process.env.CHROMIUM_BIN || '/usr/bin/chromium'

function launchChromium() {
  const profile = path.join(outDir, 'chromium-profile')
  mkdirSync(profile, { recursive: true })
  const child = spawn(
    CHROMIUM_BIN,
    [
      '--headless=new',
      '--remote-debugging-port=0',
      `--user-data-dir=${profile}`,
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-gpu',
      '--disable-crash-reporter',
      '--disable-breakpad',
      '--ignore-certificate-errors',
      `--window-size=${args.width},${args.height}`,
      'about:blank',
    ],
    { stdio: ['ignore', 'ignore', 'pipe'] },
  )
  // Watchdog for the DevTools-endpoint wait, held OUTSIDE the promise so the
  // success path can disarm it: the nine-phase rig routinely outlives 20s,
  // and a timer that survives the resolve SIGKILLs a healthy browser
  // mid-session — the CDP socket dies and the next cdp.send throws.
  let watchdog = null
  return new Promise((resolve, reject) => {
    // Every settle disarms the watchdog exactly once (promise settlement is
    // one-shot, but the 'exit'/'error' handlers may still fire afterwards;
    // against a cleared or already-fired timer clearTimeout is a no-op).
    const settle = (done, value) => {
      if (watchdog) {
        clearTimeout(watchdog)
        watchdog = null
      }
      done(value)
    }
    // A spawn failure (missing binary, EACCES — the documented macOS/Nix/WSL
    // case) emits 'error' on the child AFTER spawn() returned; without this
    // handler Node raises it as an uncaught exception and the process dies
    // OUTSIDE the report path (no ERROR: line, no report.json).
    child.on('error', (err) => {
      try {
        child.kill('SIGKILL')
      } catch {
        /* already gone */
      }
      settle(reject, new Error(`chromium could not be launched (${CHROMIUM_BIN}): ${err.message}`))
    })
    let buf = ''
    child.stderr.on('data', (d) => {
      buf += d.toString()
      const m = buf.match(/DevTools listening on (ws:\/\/\S+)/)
      if (m) settle(resolve, { child, wsUrl: m[1] })
    })
    child.on('exit', (code) => {
      try {
        child.kill('SIGKILL')
      } catch {
        /* already gone */
      }
      settle(reject, new Error(`chromium exited early (code ${code})`))
    })
    watchdog = setTimeout(() => {
      settle(reject, new Error('chromium did not expose a DevTools endpoint within 20s'))
    }, 20_000)
    watchdog.unref?.()
  })
}

// --- minimal CDP client --------------------------------------------------------

class Cdp {
  constructor() {
    this.nextId = 1
    this.pending = new Map()
  }

  async connect(wsUrl) {
    this.ws = new WebSocket(wsUrl)
    await new Promise((resolve, reject) => {
      this.ws.addEventListener('open', resolve, { once: true })
      this.ws.addEventListener('error', () => reject(new Error('CDP websocket connection failed')), { once: true })
    })
    this.ws.addEventListener('message', (ev) => {
      let msg
      try {
        msg = JSON.parse(ev.data)
      } catch {
        return
      }
      if (msg.id !== undefined && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id)
        this.pending.delete(msg.id)
        if (msg.error) reject(new Error(`CDP error (${msg.error.message ?? 'unknown'})`))
        else resolve(msg.result)
      }
    })
  }

  send(method, params = {}, sessionId) {
    const id = this.nextId++
    const payload = { id, method, params }
    if (sessionId) payload.sessionId = sessionId
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject })
      this.ws.send(JSON.stringify(payload))
      const t = setTimeout(() => {
        if (this.pending.has(id)) {
          this.pending.delete(id)
          reject(new Error(`CDP ${method} timed out`))
        }
      }, 30_000)
      t.unref?.()
    })
  }

  close() {
    try {
      this.ws.close()
    } catch {
      /* already gone */
    }
  }
}

/** Run a JS function in the page: `(fnSource)` is invoked with the given args.
 *  Arguments travel as CDP values, never as interpolated source text, so
 *  secrets (the login token) stay out of expression strings. */
async function callPageFn(cdp, sessionId, fnSource, fnArgs = []) {
  const win = await cdp.send('Runtime.evaluate', { expression: 'window', returnByValue: false }, sessionId)
  const objectId = win.result?.objectId
  if (!objectId) throw new Error('could not acquire the page global object')
  const res = await cdp.send(
    'Runtime.callFunctionOn',
    {
      objectId,
      functionDeclaration: `(${fnSource})`,
      arguments: fnArgs.map((v) => ({ value: v })),
      awaitPromise: true,
      returnByValue: true,
      userGesture: true,
    },
    sessionId,
  )
  if (res.exceptionDetails) {
    const d = res.exceptionDetails
    throw new Error(`page function failed: ${d.exception?.description ?? d.text ?? 'unknown'}`.slice(0, 500))
  }
  return res.result?.value
}

async function screenshot(cdp, sessionId, file) {
  const res = await cdp.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false }, sessionId)
  writeFileSync(file, Buffer.from(res.data, 'base64'))
}

/** Poll a page predicate until true or deadline. */
async function pollPage(cdp, sessionId, fnSource, fnArgs = [], deadlineMs = 30_000, everyMs = 300) {
  const deadline = Date.now() + deadlineMs
  for (;;) {
    const ok = await callPageFn(cdp, sessionId, fnSource, fnArgs)
    if (ok) return true
    if (Date.now() > deadline) return false
    await sleep(everyMs)
  }
}

// --- page-side snippets (plain sources; run via callPageFn) -------------------

const WAIT_BOOT = `() => !!document.querySelector('[data-testid="input-mode-search"]')`
const WAIT_TRANSCRIPT = `() => document.querySelectorAll('[data-bookmark-id]').length`

const PICK_TERM = `() => {
  const rows = [...document.querySelectorAll('[data-bookmark-id]')]
  let longest = ''
  for (const r of rows) {
    const t = (r.innerText || '').trim()
    if (t.length > longest.length) longest = t
  }
  const whole = document.body.innerText.toLowerCase()
  const freq = new Map()
  const words = longest.toLowerCase().match(/[a-zа-яё][a-zа-яё-]{5,19}/g) || []
  for (const w of words) freq.set(w, (freq.get(w) || 0) + 1)
  let term = null
  let best = 0
  for (const [w, inBlock] of freq) {
    if (w.length < 6 || inBlock < 2) continue
    const total = whole.split(w).length - 1
    if (total >= 3 && total > best) { term = w; best = total }
  }
  return {
    term,
    occurrences: best,
    blockLen: longest.length,
    rows: rows.length,
    zoom: String(document.documentElement.style.getPropertyValue('--ui-zoom') || getComputedStyle(document.documentElement).zoom || '1'),
  }
}`

const OPEN_SEARCH_MODE = `() => {
  const btn = document.querySelector('[data-testid="input-mode-search"]')
  if (!btn) return false
  btn.click()
  return true
}`

const PANEL_READY = `() => {
  const input = document.querySelector('[data-testid="search-input"]')
  return !!input && input.offsetParent !== null
}`

const TYPE_AND_RUN = `(term) => {
  const input = document.querySelector('[data-testid="search-input"]')
  if (!input) return false
  const set = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set
  set.call(input, term)
  input.dispatchEvent(new Event('input', { bubbles: true }))
  const run = document.querySelector('[data-testid="search-run"]')
  if (!run) return false
  run.click()
  return true
}`

const READ_STATE = `() => ({
  count: document.querySelector('[data-testid="search-results-count"]')?.textContent ?? null,
  marks: document.querySelectorAll('mark[data-search-mark]').length,
  activeMarks: document.querySelectorAll('mark[data-search-mark="active"]').length,
  panelError: document.querySelector('[data-testid="search-error"]')?.textContent ?? null,
})`

const MEASURE = `() => {
  const mark = document.querySelector('mark[data-search-mark="active"]')
  const row = document.querySelector('[data-search-active]')
  const r = mark ? mark.getBoundingClientRect() : null
  const rr = row ? row.getBoundingClientRect() : null
  let vp = null
  let n = row
  while (n && !(n.scrollHeight > n.clientHeight + 4)) n = n.parentElement
  if (n) vp = { scrollTop: Math.round(n.scrollTop), clientHeight: n.clientHeight, scrollHeight: n.scrollHeight }
  return {
    count: document.querySelector('[data-testid="search-results-count"]')?.textContent ?? null,
    markFound: !!mark,
    mark: r
      ? { top: Math.round(r.top), bottom: Math.round(r.bottom), left: Math.round(r.left), height: Math.round(r.height) }
      : null,
    row: rr ? { top: Math.round(rr.top), height: Math.round(rr.height) } : null,
    scrollViewport: vp,
    innerHeight: window.innerHeight,
  }
}`

// --- settle helpers -----------------------------------------------------------
// Fixed sleeps before a measurement lose to a slow settle: the reveal chain
// (fold → latch → body → mark → smooth scroll) or a content re-run on a
// loaded transcript easily outlasts 350–700ms, and a mid-flight read records
// DEAD/DRIFT for a healthy app (phase exits 1). Both helpers keep SAMPLING
// the page function until the tracked value is still for three consecutive
// readings ~200ms apart (~400ms of measured calm — two can land on an eased
// animation's plateau), bounded by a deadline; the last reading is returned
// either way. The same stillness policy the stepping phase uses.

const SETTLE_INTERVAL_MS = 200
const SETTLE_STABLE_READINGS = 3
const SETTLE_DEADLINE_MS = 3000

async function waitSettled(cdp, sessionId, fnSource, track) {
  let last = null
  let stable = 0
  const deadline = Date.now() + SETTLE_DEADLINE_MS
  for (;;) {
    const m = await callPageFn(cdp, sessionId, fnSource)
    const v = track(m)
    stable = v !== null && v === last ? stable + 1 : 0
    last = v
    if (stable >= SETTLE_STABLE_READINGS - 1) return m
    if (Date.now() > deadline) return m
    await sleep(SETTLE_INTERVAL_MS)
  }
}

/** Settle on the transcript scroll position — `fnSource` must expose
 *  `scrollViewport.scrollTop` (MEASURE; HEADER_MEASURE carries the same
 *  field). Returns the settled reading. */
const waitScrollSettled = (cdp, sessionId, fnSource = MEASURE) =>
  waitSettled(cdp, sessionId, fnSource, (m) => (m.scrollViewport ? m.scrollViewport.scrollTop : null))

/** Settle on the results counter — TYPE_STATE readings. */
const waitCountSettled = (cdp, sessionId, fnSource) =>
  waitSettled(cdp, sessionId, fnSource, (m) => (typeof m.count === 'string' ? m.count : null))

/** Parse the results counter: "i of M" (matches exist) or "N results"
 *  (none). Returns { index, total }, or null for a missing/non-numeric
 *  label. */
function parseCounter(label) {
  if (typeof label !== 'string') return null
  const m = /(\d+)\s+of\s+(\d+)/.exec(label)
  return m ? { index: parseInt(m[1], 10), total: parseInt(m[2], 10) } : null
}

// --- main ----------------------------------------------------------------------

const report = { url: BASE_URL, outDir, steps: [], warnings: [] }

try {
  const token = readWebAccessToken(args.config)
  console.log(`[1/6] config read (${path.basename(args.config)}), launching chromium -> ${outDir}`)
  const { child, wsUrl } = await launchChromium()
  const cdp = new Cdp()
  try {
    await cdp.connect(wsUrl)
    const { targetId } = await cdp.send('Target.createTarget', { url: 'about:blank' })
    const { sessionId } = await cdp.send('Target.attachToTarget', { targetId, flatten: true })
    await cdp.send('Page.enable', {}, sessionId)
    await cdp.send('Runtime.enable', {}, sessionId)

    await cdp.send('Page.navigate', { url: BASE_URL }, sessionId)
    await sleep(1500)

    console.log('[2/6] logging in (single POST /api/login)...')
    const loginStatus = await callPageFn(
      cdp,
      sessionId,
      `async (token) => {
        try {
          const res = await fetch('/api/login', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ token }),
          })
          return res.status
        } catch { return -1 }
      }`,
      [token],
    )
    if (loginStatus !== 200) {
      throw new Error(
        loginStatus === 429
          ? 'login rate-limited (429) — wait a moment and retry'
          : `login failed with status ${loginStatus}`,
      )
    }

    await cdp.send('Page.reload', { ignoreCache: true }, sessionId)
    await sleep(1500)

    console.log('[3/6] waiting for the SPA to boot...')
    if (!(await pollPage(cdp, sessionId, WAIT_BOOT, [], 60_000))) {
      const splash = await callPageFn(cdp, sessionId, `() => document.body.innerText.slice(0, 300)`)
      throw new Error(`app did not boot; page text: ${JSON.stringify(splash)}`)
    }
    if (!(await pollPage(cdp, sessionId, WAIT_TRANSCRIPT, [], 30_000))) {
      report.warnings.push('transcript rendered no bookmark rows — the active session may be empty')
    }

    console.log('[4/6] picking a search term...')
    const pick = args.term
      ? { term: args.term, occurrences: null, blockLen: null, rows: null }
      : await callPageFn(cdp, sessionId, PICK_TERM)
    report.pick = pick
    if (!pick.term) throw new Error('no suitable term found in the transcript; pass --term explicitly')
    console.log(
      `      term="${pick.term}" rows=${pick.rows ?? '?'} longestBlock=${pick.blockLen ?? '?'}ch` +
        (pick.occurrences != null ? ` estOccurrences=${pick.occurrences}` : '') +
        ` uiZoom=${pick.zoom ?? '?'}`,
    )

    if (!(await callPageFn(cdp, sessionId, OPEN_SEARCH_MODE)) ||
        !(await pollPage(cdp, sessionId, PANEL_READY, [], 10_000))) {
      throw new Error('search mode did not open (input-mode-search / search-input)')
    }
    if (!(await callPageFn(cdp, sessionId, TYPE_AND_RUN, [pick.term]))) throw new Error('could not type/run the search')
    // The counter gates every later phase (wrap totals, category
    // separability, restoration checks): if it never appears, those gates
    // silently disable and the run passes green while checking nothing.
    // Fail loudly here instead.
    if (!(await pollPage(
      cdp,
      sessionId,
      `() => { const c = document.querySelector('[data-testid="search-results-count"]'); return !!c && /\\d/.test(c.textContent) }`,
      [],
      10_000,
    ))) {
      throw new Error('search results counter never appeared within 10s ([data-testid="search-results-count"] missing or digit-less)')
    }
    const state = await callPageFn(cdp, sessionId, READ_STATE)
    report.run = { term: pick.term, ...state }
    console.log(`[5/6] search run: ${state.count ?? 'no count'}, marks=${state.marks}, activeMarks=${state.activeMarks}` +
      (state.panelError ? `, panelError="${state.panelError}"` : ''))
    if (state.panelError) report.warnings.push(`panel error: ${state.panelError}`)

    await screenshot(cdp, sessionId, path.join(outDir, 'baseline.png'))

    // --- step through matches ----------------------------------------------------
    const seen = new Set()
    for (let i = 1; i <= MAX_STEPS; i++) {
      await callPageFn(cdp, sessionId, `() => document.querySelector('[data-testid="search-next"]')?.click()`)
      // Wait until scroll stops moving (smooth scroll / reveal settle) — the
      // shared settle policy (see waitSettled above).
      const m = await waitScrollSettled(cdp, sessionId)
      const file = path.join(outDir, `step-${String(i).padStart(2, '0')}.png`)
      await screenshot(cdp, sessionId, file)
      const inView =
        m.markFound && m.mark && m.mark.top >= 0 && m.mark.bottom <= m.innerHeight
      const gap = m.mark
        ? m.mark.top < 0
          ? { side: 'above viewport by', px: -m.mark.top }
          : m.mark.bottom > m.innerHeight
            ? { side: 'below viewport by', px: m.mark.bottom - m.innerHeight }
            : { side: 'in viewport', px: 0 }
        : null
      const step = {
        i,
        file: path.basename(file),
        label: m.count,
        markFound: m.markFound,
        mark: m.mark,
        row: m.row,
        scrollViewport: m.scrollViewport,
        innerHeight: m.innerHeight,
        markInViewport: inView,
        markPosition: gap ? `${gap.side} ${gap.px}px` : null,
      }
      report.steps.push(step)
      console.log(
        `      step ${i}: ${m.count ?? '?'} | mark ${step.markPosition ?? 'not found'}` +
          ` | row.top=${m.row?.top ?? '?'} row.h=${m.row?.height ?? '?'} | scrollTop=${m.scrollViewport?.scrollTop ?? '?'}`,
      )
      // stop at wrap-around: "N of M" cycling back to a label we already
      // had. A repeated label ALONE is not proof — a dead next control (a
      // store no-op, a detached button) reproduces the SAME label forever,
      // and trusting the repeat would brand a broken app healthy after one
      // step. A real wrap has already shown every index, so require the
      // full distinct set before believing it.
      const counter = parseCounter(m.count)
      if (counter && seen.has(m.count) && seen.size >= counter.total) {
        console.log(`      wrap-around detected at "${m.count}" (${seen.size}/${counter.total} distinct labels) — stopping`)
        break
      }
      if (m.count) seen.add(m.count)
    }

    // one prev from wherever we are (wrap check backwards)
    await callPageFn(cdp, sessionId, `() => document.querySelector('[data-testid="search-prev"]')?.click()`)
    // The shared settle policy (see waitScrollSettled above), not a fixed
    // sleep: the reveal chain behind prev easily runs 350–700+ms, and a
    // mid-flight measurement would record DEAD/DRIFT for a healthy app.
    const prevMeasure = await waitScrollSettled(cdp, sessionId)
    const prevFile = path.join(outDir, 'prev-wrap.png')
    await screenshot(cdp, sessionId, prevFile)
    report.prevWrap = {
      label: prevMeasure.count,
      markInViewport:
        prevMeasure.markFound &&
        prevMeasure.mark.top >= 0 &&
        prevMeasure.mark.bottom <= prevMeasure.innerHeight,
      markPosition: prevMeasure.mark
        ? prevMeasure.mark.top < 0
          ? `above viewport by ${-prevMeasure.mark.top}px`
          : prevMeasure.mark.bottom > prevMeasure.innerHeight
            ? `below viewport by ${prevMeasure.mark.bottom - prevMeasure.innerHeight}px`
            : 'in viewport'
        : 'mark not found',
      file: path.basename(prevFile),
    }
    console.log(`[6/6] prev-wrap: ${report.prevWrap.label} — ${report.prevWrap.markPosition}`)

    // --- [7/7] block-type checkboxes + expand-button overlap ---------------------
    // COMPLETENESS in the built app: the checkbox row renders exactly one
    // checkbox per known category, all checked (catches a panel literal that
    // drifted from the category set). SEPARABILITY: each category toggles
    // independently — unchecking it re-runs the scan immediately (no Search
    // click) and re-checking restores the count exactly. The next/prev
    // cluster sits at the first row's right end — it must NOT intersect the
    // plate's absolutely-positioned expand/collapse button (the pr-8 gutter
    // keeps it clear).
    const TYPE_STATE = `() => ({
      count: document.querySelector('[data-testid="search-results-count"]')?.textContent ?? null,
    })`
    const TYPE_IDS = [
      'search-type-messages',
      'search-type-reasoning',
      'search-type-tools',
      'search-type-plans',
      'search-type-system',
    ]
    const ROW_STATE = `() => {
      const boxes = [...document.querySelectorAll('[data-testid^="search-type-"]')]
      return {
        ids: boxes.map((b) => b.getAttribute('data-testid')),
        checked: boxes.map((b) => b.checked),
      }
    }`
    const row = await callPageFn(cdp, sessionId, ROW_STATE)
    const rowAllPresent = row.ids.length === TYPE_IDS.length && TYPE_IDS.every((id) => row.ids.includes(id))
    const rowAllChecked = row.ids.length > 0 && row.checked.every(Boolean)
    const OVERLAP = `() => {
      const next = document.querySelector('[data-testid="search-next"]')
      const expand = document.querySelector('[data-testid="input-expand-toggle"]')
      if (!next || !expand) return { nextFound: !!next, expandFound: !!expand }
      const a = next.getBoundingClientRect()
      const b = expand.getBoundingClientRect()
      const intersect = !(a.right <= b.left || b.right <= a.left || a.bottom <= b.top || b.bottom <= a.top)
      return { nextFound: true, expandFound: true, intersect, next: { right: Math.round(a.right), bottom: Math.round(a.bottom) }, expand: { left: Math.round(b.left), top: Math.round(b.top), right: Math.round(b.right), bottom: Math.round(b.bottom) } }
    }`
    const before = await waitCountSettled(cdp, sessionId, TYPE_STATE)
    // Toggle comparisons read the counter's TOTAL, not the raw label: an
    // explicit re-run resets the navigation to #1, so after this phase's
    // stepping/prev-wrap the labels sit on "N of M" with N != 1 and never
    // string-match again. A category holding no matches keeps the total
    // (changed=false, restoredExactly=true); a label-format drift parses to
    // null and breaks restoredExactly, so the gate fails closed.
    const beforeTotal = parseCounter(before.count)?.total ?? null
    const toggleTotal = (m) => parseCounter(m.count)?.total ?? null
    const toggles = []
    for (const id of TYPE_IDS) {
      await callPageFn(cdp, sessionId, `() => document.querySelector('[data-testid="${id}"]')?.click()`)
      const off = await waitCountSettled(cdp, sessionId, TYPE_STATE)
      await callPageFn(cdp, sessionId, `() => document.querySelector('[data-testid="${id}"]')?.click()`)
      const back = await waitCountSettled(cdp, sessionId, TYPE_STATE)
      toggles.push({
        id,
        off: off.count,
        restored: back.count,
        changed: beforeTotal !== null && toggleTotal(off) !== beforeTotal,
        restoredExactly: beforeTotal !== null && toggleTotal(back) === beforeTotal,
      })
    }
    const typesFile = path.join(outDir, 'types-filtered.png')
    await screenshot(cdp, sessionId, typesFile)
    const overlap = await callPageFn(cdp, sessionId, OVERLAP)
    report.typeToggle = {
      before: before.count,
      row: { ids: row.ids, allPresent: rowAllPresent, allChecked: rowAllChecked },
      toggles,
      separableCount: toggles.filter((t) => t.changed).length,
      allRestoredExactly: toggles.every((t) => t.restoredExactly),
      nextButtonOverlapped: overlap.intersect === true,
      overlap,
      file: path.basename(typesFile),
    }
    console.log(
      `[7/7] row: ${rowAllPresent && rowAllChecked ? '5/5 checkboxes, all checked' : `DRIFT: ids=${JSON.stringify(row.ids)} checked=${JSON.stringify(row.checked)}`}` +
        ` | separability: ${toggles.filter((t) => t.changed).length}/5 toggles changed counts` +
        ` | restored: ${toggles.every((t) => t.restoredExactly) ? 'yes' : 'NO'}` +
        ` | next-under-expand: ${overlap.intersect === true}`,
    )

    // --- [8/8] category-filter honesty (regression: dead matches) ---------------
    // Turn reasoning + tools OFF, THEN step through next: every remaining
    // match must land on a rendered inline mark. A step without a mark means
    // the corpus counted text no surface can show (the plan_review regression:
    // resolved plan approvals counted their whole plan body while rendering a
    // one-line chip — the first N matches were unreachable). The checkboxes'
    // exact pre-phase state is restored afterwards: each toggle clicks ONLY
    // on a real state mismatch (a blind click TOGGLES — order-dependent), and
    // the restore is judged against the state captured at phase entry, so the
    // phase is independent of the checkbox states its neighbors leave behind
    // (it used to click unconditionally AFTER its stepping loop — running the
    // loop with the wrong categories, failing its own restore check on any
    // healthy transcript, and leaking the OFF state into the next phase).
    const CATEGORY_CHECKED = (id) => `() => document.querySelector('[data-testid="${id}"]')?.checked === true`
    // Set one category checkbox to `want`: click only on a mismatch, then
    // re-read to confirm the click took.
    const setCategory = async (id, want) => {
      if ((await callPageFn(cdp, sessionId, CATEGORY_CHECKED(id))) !== want) {
        await callPageFn(cdp, sessionId, `() => document.querySelector('[data-testid="${id}"]')?.click()`)
      }
      return (await callPageFn(cdp, sessionId, CATEGORY_CHECKED(id))) === want
    }
    const entryRow = await callPageFn(cdp, sessionId, ROW_STATE)
    const entryChecked = Object.fromEntries((entryRow?.ids ?? []).map((id, i) => [id, entryRow.checked[i] === true]))
    const entryCount = (await callPageFn(cdp, sessionId, TYPE_STATE))?.count ?? null
    const toggledOff = []
    for (const id of ['search-type-reasoning', 'search-type-tools']) {
      toggledOff.push({ id, off: await setCategory(id, false) })
    }
    // Zero-match guard (mirrors [9/9]): the picked term can live ENTIRELY in
    // the filtered-out categories — with reasoning+tools off the run yields
    // "0 results", prev/next go disabled, and a blind stepping loop records
    // ten "mark not found" no-ops and fails a healthy app. Detect it from
    // the settled counter and skip the loop instead (a data-dependent skip,
    // the same class [9/9] already grants its header term).
    const remaining = await waitCountSettled(cdp, sessionId, TYPE_STATE)
    const remainingCount = parseInt(/(\d+)/.exec(remaining.count ?? '')?.[1] ?? '0', 10)
    const skippedStepping = remainingCount === 0
    const dead = []
    if (skippedStepping) {
      report.warnings.push(
        '0 matches remain with reasoning+tools off — [8/8] stepping skipped (the picked term lives entirely in the filtered categories)',
      )
    } else {
      // Fresh wrap set: the earlier stepping phase consumed its labels, and the
      // [7/7] toggles reset the run to match 1 — reusing that set would stop
      // this loop after ONE step (its first label is already in the old set).
      const phaseSeen = new Set()
      for (let i = 1; i <= 10; i++) {
        await callPageFn(cdp, sessionId, `() => document.querySelector('[data-testid="search-next"]')?.click()`)
        const m = await waitScrollSettled(cdp, sessionId)
        if (!m.markFound) dead.push({ i, label: m.count })
        // Same wrap rule as the main stepping loop: only a repeat after the
        // full distinct set counts as a wrap — a no-op next would repeat
        // labels immediately and masquerade as one.
        const pc = parseCounter(m.count)
        if (pc && phaseSeen.has(m.count) && phaseSeen.size >= pc.total) break
        if (m.count) phaseSeen.add(m.count)
      }
    }
    // Restore the pre-phase state (click only on a mismatch — a category that
    // was already OFF at entry stays OFF), then let the debounced re-scan
    // settle and compare the count against the entry measurement.
    const restored = {}
    for (const id of Object.keys(entryChecked)) {
      restored[id] = await setCategory(id, entryChecked[id])
    }
    const restoredAfter8 = await waitCountSettled(cdp, sessionId, TYPE_STATE)
    const restoreMisses = Object.keys(entryChecked).filter((id) => !restored[id])
    const restoredExactly = restoreMisses.length === 0 && restoredAfter8.count === entryCount
    report.categoryHonesty = {
      toggledOff,
      remaining: remaining.count,
      deadSteps: dead,
      allLandOnMarks: dead.length === 0,
      ...(skippedStepping ? { skipped: 'no matches in remaining categories' } : {}),
      restoredExactly,
      restored,
    }
    console.log(
      `[8/8] reasoning+tools off, ${skippedStepping ? `${remaining.count} — stepping skipped` : '10 next steps'}: ` +
        `${skippedStepping ? 'nothing to check' : dead.length === 0 ? 'every step landed on a mark' : `DEAD steps: ${dead.map((d) => `#${d.i} (${d.label})`).join(', ')}`}` +
        ` | restored to entry state: ${restoredExactly ? 'yes' : `NO${restoreMisses.length ? ` (${restoreMisses.join(', ')})` : ''}`}`,
    )

    // --- [9/9] tool-header honesty (regression: header titles unsearchable) -----
    // A term that lives in TOOL-CARD HEADERS (`Read: SearchPanel.tsx`) must be
    // both counted and MARKABLE in place: after re-running the search with the
    // header term, every next step lands on a rendered inline mark (ideally
    // inside the truncated header span — recorded for diagnosis). Defaults to
    // "tsx", overridable with --header-term. Restores the primary term.
    const HEADER_MEASURE = `() => {
      const mark = document.querySelector('mark[data-search-mark="active"]')
      const count = document.querySelector('[data-testid="search-results-count"]')?.textContent ?? null
      let vp = null
      let n = document.querySelector('[data-search-active]')
      while (n && !(n.scrollHeight > n.clientHeight + 4)) n = n.parentElement
      if (n) vp = { scrollTop: Math.round(n.scrollTop), clientHeight: n.clientHeight, scrollHeight: n.scrollHeight }
      if (!mark) return { markFound: false, count, scrollViewport: vp }
      const ancestry = []
      let el = mark.parentElement
      for (let i = 0; i < 3 && el; i++) {
        ancestry.push(el.tagName.toLowerCase() + (typeof el.className === 'string' && el.className ? '.' + el.className.split(' ').slice(0, 3).join('.') : ''))
        el = el.parentElement
      }
      return { markFound: true, count, inTruncateHeader: !!mark.closest('.truncate'), ancestry, scrollViewport: vp }
    }`
    const headerTerm = args['header-term']
    if (await callPageFn(cdp, sessionId, TYPE_AND_RUN, [headerTerm])) {
      await pollPage(cdp, sessionId, `() => { const c = document.querySelector('[data-testid="search-results-count"]'); return !!c && /\\d/.test(c.textContent) }`, [], 10_000)
      // A term with zero matches keeps prev/next disabled — stepping would
      // record five "mark not found" no-ops and fail a healthy run. Detect
      // it from the counter ("0 results" carries a digit too, so the poll
      // alone cannot) and skip the stepping phase instead.
      const headerState = await callPageFn(cdp, sessionId, READ_STATE)
      const headerCount = parseInt(/(\d+)/.exec(headerState.count ?? '')?.[1] ?? '0', 10)
      const headerDead = []
      let headerFile = null
      if (headerCount === 0) {
        report.warnings.push(
          `header-term "${headerTerm}" has 0 results in this transcript — [9/9] stepping skipped (pass a --header-term the transcript contains)`,
        )
      } else {
        for (let i = 1; i <= 5; i++) {
          await callPageFn(cdp, sessionId, `() => document.querySelector('[data-testid="search-next"]')?.click()`)
          const m = await waitScrollSettled(cdp, sessionId, HEADER_MEASURE)
          if (!m.markFound) headerDead.push({ i, label: m.count })
        }
        headerFile = path.join(outDir, 'header-term.png')
        await screenshot(cdp, sessionId, headerFile)
      }
      // Restore the primary term so the rig never leaves the app on "tsx".
      await callPageFn(cdp, sessionId, TYPE_AND_RUN, [pick.term])
      await pollPage(cdp, sessionId, `() => { const c = document.querySelector('[data-testid="search-results-count"]'); return !!c && /\\d/.test(c.textContent) }`, [], 10_000)
      const restoredAfter9 = await waitCountSettled(cdp, sessionId, TYPE_STATE)
      // Restore check reads the counter's TOTAL, not the raw label — the
      // same rule as [7/7]: the explicit TYPE_AND_RUN above reset the
      // navigation to "#1 of M", while `before` was captured after the
      // stepping/prev-wrap phases sitting on "N of M" (N != 1), so the raw
      // labels can never string-match again and the rig failed a healthy
      // app. Totals compare the restored RUN, not the navigation position;
      // an unparseable label fails closed through beforeTotal's null guard.
      const restoredExactly9 =
        beforeTotal !== null && (parseCounter(restoredAfter9.count)?.total ?? null) === beforeTotal
      report.headerSearch = headerFile
        ? {
            term: headerTerm,
            deadSteps: headerDead,
            allLandOnMarks: headerDead.length === 0,
            restoredExactly: restoredExactly9,
            file: path.basename(headerFile),
          }
        : {
            term: headerTerm,
            skipped: 'no matches',
            restoredExactly: restoredExactly9,
          }
      console.log(
        headerFile
          ? `[9/9] header term "${headerTerm}", 5 next steps: ${headerDead.length === 0 ? 'every step landed on a mark' : `DEAD steps: ${headerDead.map((d) => `#${d.i} (${d.label})`).join(', ')}`}` +
              ` | restored primary term: ${restoredExactly9 ? 'yes' : 'NO'}`
          : `[9/9] header term "${headerTerm}": 0 results — stepping skipped` +
              ` | restored primary term: ${restoredExactly9 ? 'yes' : 'NO'}`,
      )
    } else {
      report.warnings.push(`header-term search "${headerTerm}" could not run (search input missing)`)
    }
  } finally {
    cdp.close()
    try {
      child.kill('SIGKILL')
    } catch {
      /* already gone */
    }
  }
} catch (err) {
  report.error = String(err?.message ?? err)
  console.error(`ERROR: ${report.error}`)
}

writeFileSync(path.join(outDir, 'report.json'), JSON.stringify(report, null, 2))
const bad = report.steps.filter((s) => !s.markInViewport)
console.log(
  `\n=== summary ===\nsteps: ${report.steps.length}, mark outside viewport: ${bad.length}` +
    (bad.length ? ` (${bad.map((s) => `#${s.i}${s.markPosition ? ` ${s.markPosition}` : ''}`).join(', ')})` : '') +
    (report.typeToggle
      ? `\ntypes: ${report.typeToggle.row.allPresent && report.typeToggle.row.allChecked ? 'row complete, all checked' : `ROW DRIFT ids=${JSON.stringify(report.typeToggle.row.ids)}`}, separability: ${report.typeToggle.separableCount}/5 toggles changed counts, restored: ${report.typeToggle.allRestoredExactly ? 'yes' : 'NO'}, next-under-expand: ${report.typeToggle.nextButtonOverlapped ? 'OVERLAP' : 'clear'}`
      : '') +
    (report.categoryHonesty
      ? report.categoryHonesty.skipped
        ? `\ncategory honesty: stepping skipped (${report.categoryHonesty.skipped}), restored: ${report.categoryHonesty.restoredExactly ? 'yes' : 'NO'}`
        : `\ncategory honesty: ${report.categoryHonesty.allLandOnMarks ? 'every step lands on a mark' : `DEAD steps: ${report.categoryHonesty.deadSteps.map((d) => `#${d.i}`).join(', ')}`}, restored: ${report.categoryHonesty.restoredExactly ? 'yes' : 'NO'}`
      : '') +
    (report.headerSearch
      ? report.headerSearch.skipped
        ? `\nheader search: term "${report.headerSearch.term}" skipped (${report.headerSearch.skipped})`
        : `\nheader search: term "${report.headerSearch.term}", ${report.headerSearch.allLandOnMarks ? 'every step lands on a mark' : `DEAD steps: ${report.headerSearch.deadSteps.map((d) => `#${d.i}`).join(', ')}`}, restored primary term: ${report.headerSearch.restoredExactly ? 'yes' : 'NO'}`
      : '') +
    `\nfull report: ${path.join(outDir, 'report.json')}`,
)
// A completed-but-failed run is a FAILED run: every criterion this rig
// exists to watch must turn the exit code non-zero so CI and scripted runs
// see the regression — report.json and the summary above stay the
// diagnostic record. Gated: any run error; an active mark outside the
// viewport on any step; a dead category/header navigation step; checkbox-row
// drift (the search-type-* row incomplete or not all checked); the next/prev
// cluster intersecting the input expand/collapse button (or the buttons
// going missing); an unrestored count after ANY phase's toggles; the
// backward wrap step landing its mark outside the viewport (prev-wrap —
// same viewport contract as the forward steps); and zero separability on a
// transcript that had matches at all (no checkbox affects the counter — a
// wiring regression; a SINGLE silent toggle may be legitimately
// data-dependent — a category with no matches in this transcript — so only
// the all-silent case fails).
const categoryDead = report.categoryHonesty ? report.categoryHonesty.deadSteps.length : 0
const headerDead = report.headerSearch && report.headerSearch.deadSteps ? report.headerSearch.deadSteps.length : 0
const types = report.typeToggle
const runCount = parseInt(/(\d+)/.exec(report.run?.count ?? '')?.[1] ?? '0', 10)
const typesFail =
  types &&
  (!types.row.allPresent ||
    !types.row.allChecked ||
    types.nextButtonOverlapped === true ||
    !types.overlap?.expandFound ||
    !types.overlap?.nextFound ||
    !types.allRestoredExactly ||
    !types.toggles.every((t) => t.restoredExactly) ||
    (runCount > 0 && types.separableCount === 0))
const restoredFail =
  (report.categoryHonesty && report.categoryHonesty.restoredExactly !== true) ||
  (report.headerSearch && report.headerSearch.restoredExactly !== true)
const prevWrapFail = report.prevWrap?.markInViewport !== true
if (report.error || bad.length > 0 || categoryDead > 0 || headerDead > 0 || typesFail || restoredFail || prevWrapFail) process.exitCode = 1
