import { icon } from './controls.js'
import { imageFor, previewURL } from './images.js'
import { pet, level, showPet, say, reward, observations } from './pet.js'
import { outcomeLabel, recoverCatalogRewards, rewardText } from './rewards.js'

const $ = (id) => document.getElementById(id)
const modal = $('modal'),
  content = modal.querySelector('.content')
const historyKey = 'stiletto.history.v1'
const demoURL = location.origin + '/example/catalog.html'
const recordCount = (n) => n === 1 ? '1 record' : n + ' records'
let capabilities = {}
let mode = 'auto',
  controller,
  view = 'table',
  records = [],
  next = '',
  contact = '',
  queued = []
let plans = [],
  firstRow = 0
let history = JSON.parse(localStorage.getItem(historyKey) || '[]')
window.addEventListener('storage', (event) => {
  if (event.key === historyKey) history = JSON.parse(event.newValue || '[]')
})
function el(tag, text) {
  const e = document.createElement(tag)
  if (text != null) e.textContent = text
  return e
}
function action(text, fn, symbol) {
  const button = el('button', text)
  if (symbol) button.prepend(icon(symbol))
  button.onclick = fn
  return button
}
function open(title, symbol) {
  modal.querySelector('h2').replaceChildren(icon(symbol), title)
  content.replaceChildren()
  modal.onkeydown = null
  if (!modal.open) modal.showModal()
  modal.scrollTop = 0
}
function ok(text, fn) {
  const button = action(text, fn)
  button.className = 'primary'
  content.append(button)
}
function field(label, id, control) {
  const wrap = el('label', label)
  control.id = id
  wrap.append(control)
  content.append(wrap)
  return control
}
modal.querySelector('.close').onclick = () => modal.close()
for (const d of [modal, $('big')]) {
  d.onclick = (e) => {
    const rect = d.getBoundingClientRect()
    if (
      e.target === d &&
      (e.clientX < rect.left ||
        e.clientX > rect.right ||
        e.clientY < rect.top ||
        e.clientY > rect.bottom)
    )
      d.close()
  }
}
for (const btn of document.querySelectorAll('.expand')) {
  const panel = btn.closest('article')
  const placeholder = document.createComment('panel')
  const label = btn.getAttribute('aria-label')
  btn.onclick = () => {
    if ($('big').open) return $('big').close()
    panel.replaceWith(placeholder)
    $('big').append(panel)
    btn.replaceChildren(icon('close'))
    btn.title = 'Close'
    btn.setAttribute('aria-label', btn.title)
    $('big').onclose = () => {
      placeholder.replaceWith(panel)
      btn.replaceChildren(icon('full'))
      btn.title = 'Expand'
      btn.setAttribute('aria-label', label)
      btn.focus()
    }
    $('big').showModal()
  }
}
$('home').onclick = () => $('url').focus()
$('rename').onclick = () => {
  open('Rename your companion', 'pencil')
  const input = field('Name', 'nickname', el('input'))
  input.value = pet.name
  input.maxLength = 12
  input.select()
  const save = () => {
    if (!input.value.trim()) return input.focus()
    pet.name = input.value.trim()
    showPet()
    modal.close()
    say('My name is now ' + pet.name + '.')
  }
  input.onkeydown = (e) => {
    if (e.key === 'Enter') save()
  }
  ok('Save', save)
}
function activeBrain() {
  if (mode !== 'auto') return 'off'
  if (pet.brain === 'minimax') return capabilities.minimax ? 'minimax' : 'off'
  if (pet.brain === 'openai') return capabilities.api ? 'openai' : 'off'
  return capabilities.codex && pet.brain !== 'off' ? 'codex' : 'off'
}
function syncBrain() {
  const provider = activeBrain()
  const missingKey = mode === 'auto' && pet.brain === 'minimax' && !capabilities.minimax
  $('brainLine').hidden = provider === 'off' && !missingKey
  $('goal').hidden = missingKey
  $('rescan').hidden = provider !== 'minimax'
  const labels = { codex: 'Codex · ChatGPT', openai: 'OpenAI API', minimax: 'MiniMax' }
  $('brainBadge').querySelector('span').textContent = missingKey ? 'Connect MiniMax' : labels[provider]
}

function miniMaxSettings(brain) {
  const panel = el('section')
  panel.id = 'miniMaxPanel'
  const label = el('label', 'MiniMax key')
  const key = el('input')
  key.id = 'miniMaxKey'
  key.type = 'password'
  key.autocomplete = 'off'
  key.maxLength = 4096
  key.spellcheck = false
  label.append(key)
  const hint = el('p')
  const links = el('div')
  for (const [name, path] of [['Get an API key', 'keys'], ['M Plan', 'plan']]) {
    const link = el('a', name + ' ↗')
    link.href = 'https://platform.minimax.io/console/' + path
    link.target = '_blank'
    link.rel = 'noopener noreferrer'
    links.append(link)
  }
  const webLabel = el('label')
  webLabel.className = 'search-option'
  const search = el('input')
  search.type = 'checkbox'
  search.id = 'miniMaxSearch'
  search.checked = !!pet.miniMaxSearch
  webLabel.append(search, 'Find sources with MiniMax · M Plan')
  const webNote = el('p')
  function updateSearch() {
    search.disabled = $('sources').value !== 'discover'
    webNote.textContent = search.disabled
      ? 'To enable search, select Automatic with public index under Source discovery.'
      : 'If no records turn up, Byte shares only the domain. This uses one request from your per-URL limit.'
  }
  const controls = el('div')
  const check = action('Test key · 1 request', () => request('test'))
  const forget = action('Forget key', () => request('forget'))
  controls.append(check, forget)
  const message = el('p')
  message.setAttribute('role', 'status')
  panel.append(label, hint, links, controls, message, webLabel, webNote)
  content.append(panel)
  const closed = new AbortController()
  modal.addEventListener('close', () => {
    key.value = ''
    closed.abort()
  }, { once: true })

  function render() {
    panel.hidden = brain.value !== 'minimax'
    if (panel.hidden) key.value = ''
    label.hidden = links.hidden = !!capabilities.minimaxEnv
    forget.hidden = label.hidden || !capabilities.minimax
    key.placeholder = capabilities.minimax ? 'Key loaded · paste a replacement' : 'API key or subscription key'
    hint.textContent = capabilities.minimaxEnv
      ? 'The server uses MINIMAX_API_KEY.'
      : 'The key stays in memory until you remove it or restart the local server.'
    message.hidden = true
  }
  function feedback(text, error = false) {
    message.className = error ? 'error' : ''
    message.textContent = text
    message.hidden = false
    message.scrollIntoView({ block: 'nearest' })
  }
  key.oninput = () => { message.hidden = true }
  async function request(action) {
    const value = action === 'forget' ? '' : key.value.trim()
    if (action !== 'forget' && !value && !capabilities.minimax) {
      feedback('Paste your MiniMax key to continue.', true)
      key.focus()
      return false
    }
    if (action === 'save' && !value) return true
    const fields = [brain, key, check, forget, content.querySelector('.primary')]
    for (const control of fields) control.disabled = true
    feedback(action === 'test' ? 'Testing MiniMax with a sample field…' : 'Updating…')
    try {
      const res = await fetch('/api/brain/minimax', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ action, key: value }),
        signal: closed.signal,
        redirect: 'error',
      })
      if (!res.ok) {
        feedback((await res.text()).trim() || 'Could not configure MiniMax.', true)
        return false
      }
      capabilities = await res.json()
      if (action !== 'test') key.value = ''
      render()
      syncBrain()
      if (action === 'test') feedback(value ? 'MiniMax responded. Click Save to use this key.' : 'MiniMax responded successfully.')
      if (action === 'forget') feedback('Key removed from the local server.')
      return true
    } catch {
      feedback('Could not connect to the local console.', true)
      return false
    } finally {
      for (const control of fields) control.disabled = false
    }
  }
  return { render, updateSearch, save: () => request('save') }
}
$('brainBadge').onclick = () => $('settings').click()
$('settings').onclick = () => {
  open('Settings', 'settings')
  const brain = field('AI provider for ' + pet.name + ' in Automatic mode', 'brain', el('select'))
  brain.add(new Option('Off', 'off'))
  for (const [value, label, available] of [
    ['codex', 'Codex · ChatGPT', capabilities.codex],
    ['minimax', capabilities.minimaxModel || 'MiniMax', true],
    ['openai', 'OpenAI API' + (capabilities.model ? ' · ' + capabilities.model : ''), capabilities.api],
  ]) {
    const option = new Option(label + (available ? '' : ' · not configured'), value)
    option.disabled = !available
    brain.add(option)
  }
  brain.value = pet.brain ?? (capabilities.codex ? 'codex' : 'off')
  if (brain.selectedOptions[0]?.disabled) brain.value = 'off'
  const help = el('p')
  content.append(help)
  const miniMax = miniMaxSettings(brain)
  const calls = field('AI request limit per URL', 'calls', el('select'))
  calls.add(new Option('1 request', '1'))
  calls.add(new Option('2 requests · allows one revision', '2'))
  calls.value = pet.calls || 2
  const tokens = field('Output token limit per request', 'tokens', el('select'))
  for (const n of [512, 1024, 2048]) tokens.add(new Option(String(n), String(n)))
  tokens.value = pet.outputTokens || 1024
  brain.onchange = () => {
    const off = brain.value === 'off'
    calls.parentElement.hidden = off
    miniMax.render()
    content.querySelector('.primary').textContent = brain.value === 'minimax' ? 'Save and use MiniMax' : 'Save'
    tokens.parentElement.hidden = off || brain.value === 'codex'
    const usage = {
      codex: 'Uses your Codex allowance in ChatGPT.',
      minimax: 'MiniMax looks for patterns even if you leave the prompt blank. It uses your plan or balance.',
      openai: 'The OpenAI API uses your credits or bills your API account.',
    }
    help.textContent = off
      ? 'Byte uses local rules. You can connect MiniMax here, sign in with codex login, or set OPENAI_API_KEY on the server.'
      : usage[brain.value] + ' The provider receives your prompt and the field structure. Your computer processes the rows.'
  }
  const select = field('Page limit per URL in Automatic mode', 'pages', el('select'))
  for (let n = 1; n <= 5; n++) select.add(new Option(n === 1 ? '1 page' : n + ' pages', n))
  select.value = pet.pages
  const sources = field('Source discovery', 'sources', el('select'))
  sources.add(new Option('Automatic with public index', 'discover'))
  sources.add(new Option('Only sources published by the site', 'published'))
  sources.add(new Option('Same origin only', 'origin'))
  sources.value = pet.sameOriginOnly ? 'origin' : pet.publishedOnly ? 'published' : 'discover'
  sources.onchange = miniMax.updateSearch
  miniMax.updateSearch()
  content.append(
    el('p', 'If the site returns no data, Byte can look for links in Common Crawl. It shares only the domain and reads records from live sources.'),
  )
  content.append(
    el('strong', 'Stiletto contact'),
    el('code', contact || 'Offline'),
    el('p', 'Set STILETTO_CONTACT when starting the console to change this address.'),
  )
  ok('Save', async () => {
    if (brain.value === 'minimax' && !(await miniMax.save())) return
    pet.brain = brain.value
    pet.miniMaxSearch = $('miniMaxSearch').checked
    pet.calls = Number(calls.value)
    pet.outputTokens = Number(tokens.value)
    syncBrain()
    pet.pages = Number(select.value)
    pet.sameOriginOnly = sources.value === 'origin'
    pet.publishedOnly = sources.value === 'published'
    showPet()
    modal.close()
    if (brain.value === 'minimax') {
      if (mode !== 'auto') strategy('auto')
      log('brain', 'MiniMax selected · automatic pattern detection')
    }
  })
  brain.onchange()
}
$('awards').onclick = () => {
  open(pet.name + '’s achievements', 'trophy')
  content.append(
    el('p', recordCount(pet.records) + ' · ' + pet.runs + (pet.runs === 1 ? ' successful run' : ' successful runs') + ' · ' + pet.xp + ' XP'),
  )
  for (const [title, name, current, goal] of [
    ['First bite', 'Feed your companion', 'treats', 1],
    ['Explorer', 'Finish a run with records', 'runs', 1],
    ['Collector', 'Extract records', 'records', 50],
    ['Short fuse', 'Tease your companion', 'pets', 10],
    ['All-rounder', 'Collect data using different strategies', 'modes', 3],
    ['Golden bell', 'Reach level 2 to unlock a bell', 'level', 2],
    ['Crown', 'Reach level 5 to unlock a crown', 'level', 5],
  ]) {
    const score = current === 'level' ? level() : current === 'modes' ? pet.modes.length : pet[current]
    const section = el('section'),
      line = el('div')
    line.append(
      icon(score >= goal ? 'star' : 'trophy'),
      el('strong', title),
      el('small', Math.min(goal, score) + ' / ' + goal),
    )
    section.append(line, el('p', name))
    content.append(section)
  }
  content.append(
    el(
      'p',
      'Each run with records earns 10 XP plus 5 per record, up to 100 XP, and at least one serving of food. Every 100 XP unlocks a level. Your companion uses 10 energy points per successful run and 2 per hour. A meal restores 25.',
    ),
  )
}
function menu(show) {
  $('menu').hidden = !show
  $('strategy').setAttribute('aria-expanded', show)
}
function strategy(value) {
  mode = value
  syncBrain()
  for (const opt of $('menu').querySelectorAll('[data-mode]')) {
    const active = opt.dataset.mode === mode
    opt.setAttribute('aria-pressed', active)
    if (active) {
      $('strategy').querySelector('span').textContent = opt.textContent
      $('strategy').firstElementChild.replaceWith(opt.firstElementChild.cloneNode(true))
    }
  }
  $('custom').hidden = mode !== 'css'
  menu(false)
}
$('strategy').onclick = () => menu($('menu').hidden)
$('menu').onclick = (e) => {
  const opt = e.target.closest('[data-mode]')
  if (opt) {
    strategy(opt.dataset.mode)
    if (mode === 'css') $('selector').focus()
    else $('url').focus()
  }
}
document.addEventListener('click', (e) => {
  if (!e.target.closest('#strategy,#menu')) menu(false)
})
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') menu(false)
  if (e.key === 'Enter' && e.target.closest('#custom')) start()
})
strategy(mode)
function setQueue(urls) {
  queued = urls
  $('url').value = urls[0] || ''
  $('many').replaceChildren(urls.length > 1 ? '+' + (urls.length - 1) : icon('plus'))
  $('many').title = urls.length > 1 ? 'Edit URLs' : 'Add multiple URLs'
}
$('url').oninput = () => setQueue([$('url').value])
$('url').onpaste = (e) => {
  const urls = e.clipboardData.getData('text/plain').trim().split(/\s+/)
  if (urls.length > 1) {
    e.preventDefault()
    many(urls)
  }
}
$('many').onclick = () => many(queued)
function many(urls) {
  open('Multiple URLs', 'list')
  const area = field('Paste one URL per line, up to 10 per batch.', 'urls', el('textarea'))
  area.value = urls.join('\n')
  area.focus()
  ok('Use URLs', () => {
    const lines = [...new Set(area.value.trim().split(/\s+/).filter(Boolean))]
    if (lines.length > 10) {
      area.setCustomValidity('You can add up to 10 URLs.')
      area.reportValidity()
      return
    }
    setQueue(lines)
    modal.close()
    $('run').focus()
  })
}

const symbols = {
  ready: '›',
  ok: '✓',
  brain: '✓',
  info: '›',
  page: '↳',
  redirect: '→',
  access: '✓',
  attempt: '↻',
  http: '·',
  strategy: '✦',
  done: '✓',
  error: '×',
  warn: '!',
  next: '→',
}
// Keep the last event visible when a strategy or pagination control opens,
// unless the user has scrolled back through earlier events.
function updateActivity(update) {
  const output = $('log').parentElement
  const stick = output.scrollHeight - output.scrollTop - output.clientHeight < 40
  update()
  if (stick) output.scrollTop = output.scrollHeight
}
function log(type, message) {
  const line = el('div')
  line.className = type
  if (type === 'http' || type === 'info' || type === 'ok') line.classList.add('technical')
  const text = el('span', message)
  line.append(el('time', new Date().toTimeString().slice(0, 8)), el('b', symbols[type] || '·'), text)
  updateActivity(() => $('log').append(line))
}

const reactions = {
  verification: 'The site requires verification.',
  robots: 'I stopped at robots.txt.',
  rate: 'The site asked me to wait.',
  blocked: 'Access restricted.',
  policy_wait: 'The site denied the request. I’ll wait.',
  session: 'The site requires a session.',
  network: 'The download stopped.',
}
$('details').onclick = () => {
  const verbose = $('log').classList.toggle('verbose')
  $('details').setAttribute('aria-pressed', verbose)
  $('details').title = verbose ? 'Hide technical details' : 'Show technical details'
  $('details').setAttribute('aria-label', $('details').title)
  const output = $('log').parentElement
  output.scrollTop = output.scrollHeight
}
$('clear').onclick = () => $('log').replaceChildren()
function state(text, kind) {
  updateActivity(() => {
    $('state').textContent = text
    $('state').className = kind
  })
}
function openMiniMaxLink() {
  if (location.hash !== '#minimax' || controller || modal.open || $('big').open) return
  window.history.replaceState(null, '', location.pathname + location.search)
  $('settings').click()
  $('brain').value = 'minimax'
  $('brain').onchange()
  if (!capabilities.minimaxEnv) $('miniMaxKey').focus({ preventScroll: true })
}
window.addEventListener('hashchange', openMiniMaxLink)

async function status(initial) {
  try {
    const res = await fetch('/api/status', { signal: AbortSignal.timeout(4000) })
    const status = await res.json()
    capabilities = status.brain || {}
    syncBrain()
    contact = status.contact
    $('connection').className = 'ok'
    $('connection').textContent = 'Engine online'
    if (initial && !controller) {
      log('ready', 'Stiletto is ready')
      if (!recovered) log('ready', 'Waiting for a URL…')
      openMiniMaxLink()
    }
  } catch {
    $('connection').className = 'error'
    $('connection').textContent = 'Offline'
    if (initial) log('error', 'Could not connect to Stiletto.')
  }
}
const recovered = recoverCatalogRewards(pet, history)
showPet()
if (recovered) {
  const earned = rewardText(recovered)
  log('done', 'Rewards restored · ' + recordCount(recovered.count) + ' · ' + earned)
  say('I recovered ' + earned, 'found')
} else if (pet.energy < 20) say('I’m hungry.', 'rest')
status(true)
setInterval(() => status(false), 30000)

const value = (v) => (v == null ? '' : typeof v === 'object' ? JSON.stringify(v) : String(v))
function columns() {
  const keys = [...new Set(records.flatMap((r) => Object.keys(r.fields)))]
  const priority = ['title', 'name', 'text', 'price', 'availability', 'description', 'alt', 'user_name', 'width', 'height', 'image_url']
  return keys.sort((a, b) => (priority.indexOf(a) + 1 || 99) - (priority.indexOf(b) + 1 || 99))
}
const views = ['table', 'gallery', 'json']
const thumbnails = new WeakMap()
const visible = new IntersectionObserver((entries) => {
  for (const { target, isIntersecting } of entries) {
    if (!isIntersecting || !target.isConnected) continue
    visible.unobserve(target)
    target.src = target.dataset.src
  }
})
function picture(row, size) {
  const { alt, title, name, description, user_name } = row.fields
  const frame = el('span')
  frame.className = 'picture ' + size
  const img = el('img')
  img.alt = alt || title || name || description || 'Photo' + (user_name ? ' by ' + user_name : '')
  img.referrerPolicy = 'no-referrer'
  img.decoding = 'async'
  const src = previewURL(imageFor(row), { thumb: 160, tile: 460, large: 1440 }[size])
  if (src.startsWith('https:')) img.crossOrigin = 'anonymous'
  const placeholder = icon('image')
  frame.append(placeholder, img)
  img.onerror = () => {
    img.remove()
    frame.classList.add('unavailable')
    frame.title = 'Preview unavailable'
    if (size !== 'thumb') frame.append(el('span', frame.title))
  }
  img.onload = () => placeholder.remove()
  if (size === 'large') img.src = src
  else img.dataset.src = src
  return frame
}
function thumbnail(row, size) {
  // Streaming rebuilds the table. Reuse the actual images across those renders.
  if (!thumbnails.has(row)) thumbnails.set(row, {})
  const cache = thumbnails.get(row)
  const frame = (cache[size] ||= picture(row, size))
  const pending = frame.querySelector('img:not([src])')
  if (pending) visible.observe(pending)
  return frame
}
function gallery(items) {
  const grid = el('div')
  grid.className = 'gallery'
  for (const i of items) {
    const row = records[i]
    const tile = action('', () => detail(row, i))
    const caption = row.fields.user_name || row.fields.title || row.fields.name || row.fields.alt
    tile.setAttribute('aria-label', 'View record ' + (i + 1) + (caption ? ' · ' + caption : ''))
    const number = el('span', '#' + (i + 1))
    number.className = 'photo-number'
    tile.append(thumbnail(row, 'tile'), number)
    if (caption) tile.append(el('b', caption))
    grid.append(tile)
  }
  return grid
}
function resultsTable(items, hasImages) {
  const table = el('table')
  const head = table.createTHead().insertRow()
  const keys = columns()
  head.append(el('th', '#'))
  if (hasImages) head.append(el('th', 'Image'))
  for (const name of keys) head.append(el('th', name))
  const body = table.createTBody()
  for (const i of items) {
    const record = records[i]
    const tr = body.insertRow()
    tr.tabIndex = 0
    tr.title = 'View record ' + (i + 1)
    tr.insertCell().textContent = i + 1
    if (hasImages) {
      const cell = tr.insertCell()
      cell.className = 'photo-cell'
      if (imageFor(record)) cell.append(thumbnail(record, 'thumb'))
      else cell.textContent = '—'
    }
    for (const key of keys)
      tr.insertCell().textContent = Object.hasOwn(record.fields, key) ? value(record.fields[key]) : '—'
    tr.onclick = () => detail(record, i)
    tr.onkeydown = (e) => {
      if (e.key === 'Enter') tr.click()
    }
  }
  return table
}

let photos = []
function display() {
  visible.disconnect()
  const indexes = records.map((_, i) => i)
  photos = indexes.filter((i) => imageFor(records[i]))
  $('gallery').hidden = !photos.length
  if (view === 'gallery' && !photos.length) view = 'table'
  $('count').textContent = records.length
  $('empty').hidden = records.length > 0
  $('rows').hidden = !records.length
  $('save').disabled = !records.length
  for (const name of views) $(name).setAttribute('aria-pressed', view === name)
  if (!records.length) {
    $('rows').replaceChildren()
    return
  }
  if (view === 'json') {
    $('rows').replaceChildren(el('pre', JSON.stringify(records.map((r) => r.fields), null, 2)))
    return
  }
  const pageSize = 100
  const all = view === 'gallery' ? photos : indexes
  const page = all.slice(firstRow, firstRow + pageSize)
  $('rows').replaceChildren(view === 'gallery' ? gallery(page) : resultsTable(page, photos.length))
  if (all.length > pageSize) {
    const pager = el('div')
    pager.className = 'pager'
    function move(by) {
      firstRow += by
      display()
      $('rows').scrollTo(0, 0)
    }
    const prev = action('Previous', () => move(-pageSize))
    const next = action('Next', () => move(pageSize))
    prev.disabled = firstRow === 0
    next.disabled = firstRow + pageSize >= all.length
    pager.append(prev, firstRow + 1 + '–' + (firstRow + page.length) + ' of ' + all.length, next)
    $('rows').prepend(pager)
  }
}

function photoDetail(row, i) {
  const frame = picture(row, 'large')
  const bar = el('div')
  bar.className = 'photo-nav'
  const { user_name, width, height } = row.fields
  const label = [user_name, width && height ? width + ' × ' + height : ''].filter(Boolean).join(' · ')
  if (label) bar.append(el('span', label))
  const original = el('a', 'Open image ↗')
  original.href = imageFor(row)
  original.target = '_blank'
  original.rel = 'noopener noreferrer'
  bar.append(original)
  content.append(frame, bar)
  if (photos.length < 2) return
  const move = (by) => {
    const index = photos[(photos.indexOf(i) + by + photos.length) % photos.length]
    detail(records[index], index)
    content.querySelector(by === 1 ? '.forward' : '.back').focus({ preventScroll: true })
  }
  for (const by of [-1, 1]) {
    const button = action('', () => move(by), 'right')
    button.className = 'icon ' + (by === 1 ? 'forward' : 'back')
    button.title = by === 1 ? 'Next image' : 'Previous image'
    button.setAttribute('aria-label', button.title)
    frame.append(button)
  }
  modal.onkeydown = (e) => {
    if (e.altKey || e.ctrlKey || e.metaKey) return
    if (e.key === 'ArrowRight') move(1)
    if (e.key === 'ArrowLeft') move(-1)
  }
}
function detail(row, i) {
  open('Record ' + (i + 1), 'data')
  if (imageFor(row)) photoDetail(row, i)
  content.append(el('p', row.url))
  if (row.fields.photo_id && /^https:\/\/unsplash\.com\//.test(row.fields.page_url)) {
    const photo = new URL(row.fields.page_url)
    if (photo.origin === 'https://unsplash.com' && !photo.username && !photo.password) {
      photo.searchParams.set('utm_source', 'stiletto_byte')
      photo.searchParams.set('utm_medium', 'referral')
      const link = el('a', 'View photo on Unsplash ↗')
      link.href = photo.href
      link.target = '_blank'
      link.rel = 'noopener noreferrer'
      content.append(link)
    }
  }
  for (const [key, v] of Object.entries(row.fields)) {
    const section = el('section'),
      line = el('div'),
      src = row.sources?.[key]
    const copy = action(
      'Copy',
      async () => {
        try {
          await navigator.clipboard.writeText(value(v))
          copy.textContent = 'Copied'
        } catch {
          copy.textContent = 'Select the value'
        }
      },
      'copy',
    )
    line.append(el('strong', key), copy)
    section.append(line, el('span', value(v)))
    if (src)
      section.append(
        el('code', src.source.toUpperCase() + ' · ' + src.selector + (src.attr ? ' → ' + src.attr : '')),
      )
    if (typeof v === 'string' && ['href', 'product_url', 'page_url', 'url'].includes(key)) {
      try {
        const target = new URL(v, row.url)
        if (/^https?:$/.test(target.protocol) && !controller)
          section.append(
            action(
              'Use this URL',
              () => {
                modal.close()
                if ($('big').open) $('big').close()
                setQueue([target.href])
                strategy('auto')
                $('url').focus()
              },
              'link',
            ),
          )
      } catch {}
    }
    content.append(section)
  }
}
for (const name of views)
  $(name).onclick = () => {
    if (view === name) return
    if (view === 'gallery' || name === 'gallery') firstRow = 0
    view = name
    display()
    $('rows').scrollTo(0, 0)
  }
function download(type) {
  const csvCell = (v) => {
    let text = value(v)
    if (typeof v === 'string' && /^\s*[=+@-]/.test(text)) text = "'" + text
    return '"' + text.replaceAll('"', '""') + '"'
  }
  const keys = columns()
  const csvLine = (values) => values.map(csvCell).join(',')
  const data =
    type === 'csv'
      ? '\ufeff' +
        [
          csvLine(keys),
          ...records.map((row) =>
            csvLine(keys.map((key) => (Object.hasOwn(row.fields, key) ? row.fields[key] : ''))),
          ),
        ].join('\r\n')
      : JSON.stringify(
          records.map((r) => r.fields),
          null,
          2,
        )
  const url = URL.createObjectURL(
    new Blob([data], { type: type === 'csv' ? 'text/csv;charset=utf-8' : 'application/json' }),
  )
  const a = el('a')
  a.href = url
  a.download = 'stiletto-' + Date.now() + '.' + type
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 10000)
  modal.close()
}
$('save').onclick = () => {
  open('Download data', 'download')
  content.append(
    el('p', recordCount(records.length) + ' with all fields.'),
    action('CSV', () => download('csv'), 'table'),
    action('JSON', () => download('json'), 'code'),
  )
}

function flow() {
  const button = $('flow'),
    plan = plans.at(-1)
  button.hidden = !plan
  if (!plan) return
  const media = mediaName(plan.media)
  const kind = plan.provider || (plan.local ? 'Local' : media)
  const selector =
    plan.selector || { CSV: 'Headers', HTML: 'Metadata + CSS', JSON: 'Root object' }[media]
  button.replaceChildren(
    icon('spark'),
    el('strong', kind),
    icon('right'),
    el('span', selector),
    icon('right'),
    el('span', plan.fields.length === 1 ? '1 field' : plan.fields.length + ' fields'),
    icon('right'),
  )
}
function mediaName(media) {
  if (media.startsWith('image/')) return 'Image'
  if (media === 'text/tab-separated-values') return 'Lite'
  if (media.includes('json')) return 'JSON'
  if (media === 'text/csv') return 'CSV'
  if (media.includes('xml') && !media.includes('html')) return 'XML'
  return 'HTML'
}
$('flow').onclick = () => {
  open('Extraction strategy', 'spark')
  for (const plan of plans) {
    const section = el('section')
    const page = records.filter((row) => row.url === plan.url)
    section.append(el('strong', plan.label), el('p', plan.url))
    if (plan.evidence) section.append(el('code', 'Source · ' + plan.evidence))
    if (plan.follow) section.append(el('code', 'Pagination → ' + plan.follow))
    for (const key of plan.fields) {
      const sources = new Set()
      for (const row of page) {
        if (!Object.hasOwn(row.sources, key)) continue
        const src = row.sources[key]
        sources.add(src.source.toUpperCase() + ' ' + src.selector + (src.attr ? ' → ' + src.attr : ''))
      }
      section.append(
        el('strong', key),
        el('code', Array.from(sources).join(' / ') || 'No matches'),
      )
    }
    content.append(section)
  }
  if (!controller)
    ok('Change strategy', () => {
      modal.close()
      if ($('big').open) $('big').close()
      $('strategy').focus()
      setTimeout(() => menu(true), 0)
    })
}
function remember(job, rows, outcome, plans) {
  const item = { job: { ...job, goal: undefined }, time: Date.now(), outcome, count: rows.length, rows, plans }
  // Keep summaries even when a run is too large to cache in the browser.
  if (JSON.stringify(item).length > 1000000) {
    delete item.rows
    delete item.plans
    log('warn', 'This result is too large to save in history. Download it before leaving.')
  }
  history.unshift(item)
  history = history.slice(0, 20)
  while (JSON.stringify(history).length > 1800000) {
    const old = history.findLast((h) => h.rows)
    if (!old) break
    delete old.rows
    delete old.plans
  }
  try {
    localStorage.setItem(historyKey, JSON.stringify(history))
  } catch {
    log('warn', 'Not enough browser storage to save history.')
  }
}
$('history').onclick = () => {
  open('History', 'history')
  if (!history.length) content.append(el('p', 'Your last 20 runs will appear here.'))
  for (const item of history) {
    const section = el('section'),
      actions = el('div')
    const { job, rows, count, outcome } = item
    section.append(
      el('strong', job.url),
      el(
        'p',
        [new Date(item.time).toLocaleString('en-US'), outcomeLabel(outcome), recordCount(count)].join(' · '),
      ),
    )
    function load() {
      modal.close()
      setQueue([job.url === location.origin + '/ejemplo/catalogo.html' ? demoURL : job.url])
      strategy(job.mode)
      $('selector').value = job.selector
      $('attr').value = job.attribute
    }
    if (rows?.length)
      actions.append(
        action(
          'View data',
          () => {
            load()
            firstRow = 0
            records = rows
            plans = item.plans || []
            flow()
            next = ''
            $('next').hidden = true
            display()
            state('History', '')
            say('Here are the saved records.')
            log('info', 'Saved records from ' + job.url)
          },
          'table',
        ),
      )
    actions.append(
      action(
        'Reuse',
        () => {
          load()
          $('url').focus()
        },
        'refresh',
      ),
    )
    section.append(actions)
    content.append(section)
  }
  if (history.length)
    content.append(
      action(
        'Clear saved history',
        () => {
          if (confirm('Delete Stiletto results saved in this browser?')) {
            history = []
            localStorage.removeItem(historyKey)
            modal.close()
          }
        },
        'trash',
      ),
    )
}

function busy(on) {
  for (const id of [
    'strategy',
    'url',
    'many',
    'history',
    'selector',
    'attr',
    'settings',
    'goal',
    'brainBadge',
    'rescan',
    'demo',
    'next',
  ])
    $(id).disabled = on
  $('run').replaceChildren(on ? 'Stop' : 'Scrape', icon(on ? 'stop' : 'enter'))
  $('empty').querySelector('strong').textContent = on ? 'Looking for data…' : 'No records yet'
  $('demo').hidden = on
}
async function scrape(job, signal, watch) {
  const headers = { 'Content-Type': 'application/json' }
  const response = await fetch('/api/scrape', {
    method: 'POST',
    headers,
    body: JSON.stringify(job),
    signal,
  })
  if (!response.ok) throw new Error(await response.text())
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let pending = '',
    finished = false,
    frame
  try {
    while (true) {
      const { value, done } = await reader.read()
      if (done) break
      pending += value
      const lines = pending.split('\n')
      pending = lines.pop()
      for (const line of lines) {
        const { type, message, data } = JSON.parse(line)
        if (type === 'error') throw Object.assign(new Error(message), { category: data })
        if (type === 'row') {
          records.push(data)
          watch.row(data.fields)
          frame ||= requestAnimationFrame(() => {
            display()
            frame = null
          })
          continue
        }
        if (type === 'plan') {
          watch.plan(data.provider || mediaName(data.media))
          plans.push(data)
          updateActivity(flow)
          continue
        }
        if (type === 'page') {
          watch.page()
          log(type, message)
          continue
        }
        if (type === 'access') watch.access()
        if (type === 'attempt') watch.attempt(message)
        if (type === 'strategy') {
          log(type, message)
          log('info', 'Fields · ' + data.join(', '))
        } else if (type === 'next') next = data
        else if (type === 'done') finished = true
        else log(type, message)
      }
    }
    if (!finished) throw new Error('Connection interrupted.')
  } finally {
    cancelAnimationFrame(frame)
    display()
    reader.releaseLock()
  }
}
$('rescan').onclick = () => start(false, true)
async function start(append = false, rescan = false) {
  if (controller) {
    controller.abort()
    return
  }
  if (!$('url').value.trim()) {
    $('url').focus()
    say('Paste a link to get started.', 'unsure')
    return
  }
  if (mode === 'css' && !$('selector').value.trim()) {
    $('selector').focus()
    say('Enter a CSS selector.')
    return
  }
  const urls = queued.length > 1 ? queued : [$('url').value.trim()]
  if (mode === 'auto' && pet.brain === 'minimax' && !capabilities.minimax) {
    log('warn', 'No MiniMax key in Settings. Using local rules.')
  }
  const jobs = urls.map((input) => ({
    url: /^[a-z][a-z0-9+.-]*:/i.test(input) ? input : 'https://' + input,
    mode,
    brain: activeBrain(),
    miniMaxSearch: activeBrain() === 'minimax' && !!pet.miniMaxSearch && !pet.sameOriginOnly && !pet.publishedOnly,
    rescanPatterns: activeBrain() === 'minimax' && rescan,
    goal: activeBrain() === 'off' ? '' : $('goal').value.trim(),
    calls: pet.calls || 2,
    outputTokens: pet.outputTokens || 1024,
    selector: $('selector').value.trim(),
    attribute: $('attr').value.trim(),
    pages: pet.pages,
    sameOriginOnly: !!pet.sameOriginOnly,
    publishedOnly: !!pet.publishedOnly,
  }))
  for (const job of jobs) {
    try {
      const parsed = new URL(job.url)
      if (!/^https?:$/.test(parsed.protocol) || parsed.username || parsed.password) throw new Error()
    } catch {
      state('Invalid URL', 'error')
      log('error', 'Enter an HTTP or HTTPS URL without credentials.')
      say('That link is invalid. Try another one.', 'unsure')
      return
    }
  }
  controller = new AbortController()
  const { signal } = controller
  next = ''
  $('next').hidden = true
  if (!append) {
    records = []
    plans = []
    firstRow = 0
  }
  flow()
  display()
  menu(false)
  busy(true)
  state('Running', 'busy')
  const output = $('log').parentElement
  output.scrollTop = output.scrollHeight
  const watch = observations()
  let errors = 0, pauses = 0
  let reaction
  try {
    for (const job of jobs) {
      if (signal.aborted) break
      const offset = records.length,
        planOffset = plans.length
      let outcome = 'Completed'
      try {
        await scrape(job, signal, watch)
        const count = records.length - offset
        if (count) {
          const source = sourceType(plans[planOffset])
          if (source) outcome = source
          const summary = recordCount(count)
          const earned = reward(count, job.mode)
          log('done', [summary, source, earned].filter(Boolean).join(' · '))
        } else log('warn', 'No records for this URL.')
      } catch (err) {
        errors++
        outcome = signal.aborted ? 'Stopped' : 'Error'
        if (signal.aborted) log('warn', 'Extraction stopped')
        else {
          const paused = err.category === 'policy_wait'
          if (paused) {
            pauses++
            outcome = 'Paused'
          }
          reaction = reactions[err.category]
          log(paused ? 'warn' : 'error', err.message)
        }
      }
      remember(job, records.slice(offset), outcome, plans.slice(planOffset))
    }
    if (signal.aborted) {
      state('Stopped', '')
      say('Taking a break.', 'rest')
    } else if (pauses === jobs.length && !records.length) {
      state('Paused', 'paused')
      say(reactions.policy_wait, 'unsure')
    } else if (errors) {
      state(records.length ? 'Partial' : 'Error', 'error')
      say(
        records.length ? 'I recovered some of the data.' : reaction || 'I couldn’t read the site.',
        'unsure',
      )
    } else if (plans.some(sourceType)) {
      const sources = new Set(plans.map(sourceType))
      const origin = sources.size === 1 ? sourceType(plans[0]) : 'Mixed'
      state(origin, 'alternate')
      watch.finish(origin)
    } else {
      state('Completed', 'ok')
      watch.finish()
    }
  } finally {
    controller = null
    busy(false)
    updateActivity(() => {
      $('next').hidden = !next || jobs.length !== 1
    })
  }
}
function sourceType(plan) {
  if (plan?.provider) return plan.provider
  if (plan?.media === 'text/tab-separated-values') return 'Unsplash Lite'
  return ''
}
$('launch').onsubmit = (e) => {
  e.preventDefault()
  start()
}
$('demo').onclick = () => {
  strategy('auto')
  setQueue([demoURL])
  start()
}
$('next').onclick = () => {
  strategy('auto')
  setQueue([next])
  start(true)
}
