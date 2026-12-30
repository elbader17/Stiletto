import { icon } from './controls.js'
import { createMotion } from './motion.js'
import { credit, levelFor, rewardText } from './rewards.js'
const $ = (id) => document.getElementById(id)
const key = 'stiletto.byte.v1'
const interval = 60 * 60 * 1000
export const pet = {
  name: 'Byte',
  energy: 80,
  food: 2,
  xp: 0,
  treats: 0,
  pets: 0,
  updated: Date.now(),
  records: 0,
  runs: 0,
  sound: false,
  pages: 3,
  modes: [],
  ...JSON.parse(localStorage.getItem(key) || '{}'),
}
export const level = () => levelFor(pet.xp)
const cat = $('cat')
let timer, audio, reaction
const current = { message: 'Give me a URL.', mood: 'idle' }
const motion = createMotion((mood) => {
  current.mood = mood
  render()
}, window.matchMedia('(prefers-reduced-motion: reduce)'))
function render() {
  const message = reaction?.message ?? current.message
  const mood = reaction?.mood ?? current.mood
  if ($('speech').textContent !== message) $('speech').textContent = message
  if (cat.dataset.mood !== mood) cat.dataset.mood = mood
}
export function say(message, mood = 'idle') {
  clearTimeout(timer)
  reaction = null
  current.message = message
  motion.reset(mood)
}
function progress(message, mood) {
  current.message = message
  motion.request(mood)
  render()
}
// A snack can finish while the scraper keeps updating the underlying pose.
function respond(message, mood = 'snarl', duration = 1800) {
  clearTimeout(timer)
  if (mood && cat.dataset.mood === mood) {
    // Re-arm even the short animations that have already finished (e.g. the fish).
    delete cat.dataset.mood
    cat.getBoundingClientRect()
  }
  reaction = { message, mood }
  render()
  timer = setTimeout(() => {
    reaction = null
    render()
  }, duration)
}

const categories = [
  ['price', 'prices', ['price', 'precio']],
  ['image', 'images', ['image', 'image_url', 'imagen']],
  ['link', 'links', ['href', 'url', 'product_url']],
  ['match', 'matches', ['value']],
]

// Only observe fields that actually matched. Read at most one title per page
// and group bursts of rows so a fast response never floods the status region.
export function observations() {
  say('Looking for data…', 'searching')
  const counts = categories.map(() => 0)
  let pages = 0,
    rows = 0,
    sample = '',
    lastUpdate = 0
  function summary() {
    const found = []
    for (const [i, n] of counts.entries()) {
      if (n) found.push(n + ' ' + categories[i][n === 1 ? 0 : 1])
    }
    if (!found.length) return rows === 1 ? '1 record' : rows + ' records'
    return found.slice(0, 2).join(' and ')
  }
  return {
    page() {
      pages++
      if (pages === 1) progress('Checking access…', 'searching')
      else {
        const count = rows ? 'I’ve got ' + summary() + '. ' : ''
        progress(count + 'Scanning page ' + pages + '…', 'reading')
        if (sample && !reaction) respond('I found “' + sample + '”.', null, 1000)
      }
      sample = ''
    },
    attempt(message) {
      progress(message + '…', 'searching')
    },
    access() {
      progress('Reading the page…', 'reading')
    },
    plan(kind) {
      progress('Scanning ' + kind + '…', 'reading')
    },
    row(fields) {
      rows++
      const keys = new Set(
        Object.keys(fields)
          .filter((k) => fields[k] != null && String(fields[k]).trim())
          .map((k) => k.toLowerCase()),
      )
      categories.forEach(([, , names], i) => {
        if (names.some((k) => keys.has(k))) counts[i]++
      })
      const title = fields.title || fields.name || fields.nombre
      if (!sample && typeof title === 'string') {
        const text = title.trim().replace(/\s+/g, ' ')
        sample = text.length > 24 ? text.slice(0, 23) + '…' : text
      }
      const now = performance.now()
      if (rows === 1 || now - lastUpdate > 800) {
        lastUpdate = now
        progress('I’ve got ' + summary() + '.', 'extracting')
      } else motion.request('extracting')
    },
    finish(source) {
      const where = source && source !== 'Mixed' ? ' from ' + source : ''
      if (rows) progress('I found ' + summary() + where + '.', 'found')
      else say('Nothing yet. Try a different strategy.', 'unsure')
    },
  }
}
function chime(notes) {
  if (!pet.sound || !window.AudioContext) return
  audio ||= new AudioContext()
  if (audio.state === 'suspended') audio.resume()
  notes.forEach((frequency, i) => {
    const voice = audio.createOscillator(),
      gain = audio.createGain()
    const start = audio.currentTime + i * 0.095
    voice.type = 'sine'
    voice.frequency.value = frequency
    gain.gain.setValueAtTime(0.025, start)
    gain.gain.exponentialRampToValueAtTime(0.0001, start + 0.16)
    voice.connect(gain).connect(audio.destination)
    voice.start(start)
    voice.stop(start + 0.17)
  })
}
export function showPet() {
  const elapsed = Math.floor((Date.now() - pet.updated) / interval)
  if (elapsed > 0) {
    pet.energy = Math.max(0, pet.energy - 2 * elapsed)
    pet.updated += elapsed * interval
  }
  $('level').textContent = 'Lv. ' + level()
  $('cat').classList.toggle('has-charm', level() >= 2)
  $('cat').classList.toggle('royal', level() >= 5)
  $('cat').classList.toggle('tired', pet.energy < 20)
  $('name').textContent = pet.name
  $('cat').setAttribute('aria-label', 'Tease ' + pet.name)
  $('energyLabel').textContent = pet.energy + '%'
  $('energy').value = pet.energy
  cat.querySelector('.cells').setAttribute('width', Math.round((pet.energy * 19) / 100))
  const target = level() * 100
  $('xp').max = target
  $('xp').value = pet.xp
  $('xpLabel').textContent = pet.xp + '/' + target
  $('xpLabel').title = 'Total XP · ' + (target - pet.xp) + ' XP to the next level'
  $('food').textContent = pet.food
  $('feed').title = 'One serving restores 25 energy points'
  $('sound').title = pet.sound ? 'Mute' : 'Enable sound'
  $('sound').setAttribute('aria-label', $('sound').title)
  $('sound').replaceChildren(icon(pet.sound ? 'sound' : 'mute'))
  const data = JSON.stringify(pet)
  if (localStorage.getItem(key) !== data) {
    try {
      localStorage.setItem(key, data)
    } catch {
      say('I couldn’t save my progress.')
    }
  }
}
$('sound').onclick = () => {
  pet.sound = !pet.sound
  showPet()
  chime([523, 784])
}
$('cat').onclick = $('pet').onclick = () => {
  pet.pets++
  respond(['Don’t even think about it.', 'Watch the claws.', 'Looking for a fight?'][pet.pets % 3])
  chime([164, 110, 82])
  showPet()
}
$('feed').onclick = () => {
  if (pet.energy >= 100) return respond('I’m full.')
  if (!pet.food) return respond('Out of food. Bring me some data.', 'rest')
  pet.food--
  pet.treats++
  const before = pet.energy
  pet.energy = Math.min(100, pet.energy + 25)
  respond('+' + (pet.energy - before) + ' energy.', 'feeding', 2100)
  chime([440, 523])
  showPet()
}
export function reward(count, mode) {
  const old = level()
  const earned = credit(pet, count, mode)
  if (!earned) return ''
  showPet()
  chime(level() > old ? [523, 659, 784] : [523, 659])
  return rewardText(earned) + (level() > old ? ' · Lv. ' + level() : '')
}
window.addEventListener('storage', (event) => {
  if (event.key === key && event.newValue) {
    Object.assign(pet, JSON.parse(localStorage.getItem(key) || '{}'))
    showPet()
  }
})
setInterval(showPet, 60000)
