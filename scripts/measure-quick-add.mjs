#!/usr/bin/env node
// Times the keyboard quick-add flow (⌘K → type → ↵ → 4 → → → ↵) in headless Chrome over CDP.
// Usage: node scripts/measure-quick-add.mjs <base-url>   (scripts/measure-quick-add.sh starts an isolated server)
// No dependencies: Node 24 has fetch and WebSocket built in.
import { spawn } from 'node:child_process'
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const base = process.argv[2]
if (!base) {
  console.error('usage: measure-quick-add.mjs <base-url>')
  process.exit(2)
}
const chromePath = process.env.CHROME_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
const queries = (process.env.QUICK_ADD_QUERIES || '듄 파트2|기생충|소년이 온다|https://youtu.be/BMMT97_eSI8|헤어질 결심').split('|')
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

const profile = await mkdtemp(join(tmpdir(), 'quick-add-chrome-'))
const chrome = spawn(chromePath, [
  '--headless=new', '--remote-debugging-port=0', `--user-data-dir=${profile}`, '--no-first-run', '--no-default-browser-check',
  '--window-size=1280,800', 'about:blank',
], { stdio: 'ignore' })

let socket
try {
  let port
  for (let i = 0; i < 100 && !port; i++) {
    await sleep(100)
    port = (await readFile(join(profile, 'DevToolsActivePort'), 'utf8').catch(() => '')).split('\n')[0]
  }
  if (!port) throw new Error('Chrome did not start')
  const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()
  const target = targets.find((item) => item.type === 'page')
  socket = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((resolve, reject) => { socket.onopen = resolve; socket.onerror = reject })
  let nextId = 0
  const pending = new Map()
  socket.onmessage = ({ data }) => {
    const message = JSON.parse(data)
    const waiter = pending.get(message.id)
    if (!waiter) return
    pending.delete(message.id)
    if (message.error) waiter.reject(new Error(message.error.message))
    else waiter.resolve(message.result)
  }
  const send = (method, params = {}) => new Promise((resolve, reject) => {
    const id = ++nextId
    pending.set(id, { resolve, reject })
    socket.send(JSON.stringify({ id, method, params }))
  })
  const evaluate = async (expression) => (await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })).result.value
  const waitFor = async (expression, timeout = 15000) => {
    const start = performance.now()
    while (performance.now() - start < timeout) {
      if (await evaluate(expression)) return performance.now()
      await sleep(5)
    }
    throw new Error(`timed out waiting for ${expression}`)
  }
  const key = async (keyName, { code = keyName, vk = 0, text, modifiers = 0 } = {}) => {
    await send('Input.dispatchKeyEvent', { type: text ? 'keyDown' : 'rawKeyDown', key: keyName, code, windowsVirtualKeyCode: vk, text, modifiers })
    await send('Input.dispatchKeyEvent', { type: 'keyUp', key: keyName, code, windowsVirtualKeyCode: vk, modifiers })
  }

  await send('Page.enable')
  await send('Runtime.enable')
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false })
  await send('Page.navigate', { url: base })
  await waitFor(`!!document.querySelector('button[aria-label="작품 기록"]')`)

  const runs = []
  for (const query of queries) {
    await evaluate('performance.clearResourceTimings(), true')
    const t0 = performance.now()
    await key('k', { code: 'KeyK', vk: 75, modifiers: 2 }) // Ctrl+K; the app accepts ⌘ or Ctrl.
    const tOpen = await waitFor(`document.activeElement?.hasAttribute('cmdk-input')`)
    await send('Input.insertText', { text: query })
    const tTyped = performance.now()
    const tResults = await waitFor(`(() => { const el = document.querySelector('[cmdk-item][aria-selected="true"]:not([aria-disabled="true"])'); return !!el && el.getAttribute('data-value') !== '__manual' })()`)
    const picked = await evaluate(`document.querySelector('[cmdk-item][aria-selected="true"] b')?.textContent`)
    await key('Enter', { vk: 13, text: '\r' })
    await waitFor(`document.activeElement?.getAttribute('role') === 'slider'`)
    await key('4', { code: 'Digit4', vk: 52, text: '4' })
    await key('ArrowRight', { vk: 39 })
    const rating = await evaluate(`document.activeElement?.getAttribute('aria-valuenow')`)
    const tEnter = performance.now()
    await key('Enter', { vk: 13, text: '\r' })
    const tSaved = await waitFor(`!!document.querySelector('.qa-toast')?.textContent.includes('기록했어요')`)
    const timings = await evaluate(`performance.getEntriesByType('resource').filter((e) => e.name.includes('/api/')).map((e) => ({ path: new URL(e.name).pathname, ms: Math.round(e.duration) }))`)
    const toast = await evaluate(`document.querySelector('.qa-toast p')?.textContent`)
    const run = {
      query, picked, rating, toast,
      openMs: Math.round(tOpen - t0),
      resultsAfterTypingMs: Math.round(tResults - tTyped),
      saveMs: Math.round(tSaved - tEnter),
      totalMs: Math.round(tSaved - t0),
      searchRequestMs: timings.filter((t) => t.path === '/api/search').map((t) => t.ms),
      worksRequestsMs: timings.filter((t) => t.path === '/api/works').map((t) => t.ms),
    }
    runs.push(run)
    console.log(JSON.stringify(run))
    await evaluate(`document.querySelector('.qa-toast-close')?.click(), true`)
    await sleep(300)
  }
  const stat = (field) => {
    const values = runs.map((run) => run[field]).sort((a, b) => a - b)
    return { min: values[0], median: values[Math.floor(values.length / 2)], max: values.at(-1) }
  }
  console.log(JSON.stringify({ summary: { runs: runs.length, resultsAfterTypingMs: stat('resultsAfterTypingMs'), saveMs: stat('saveMs'), totalMs: stat('totalMs') } }))
} finally {
  socket?.close()
  chrome.kill('SIGTERM')
  await sleep(300)
  await rm(profile, { recursive: true, force: true })
}
