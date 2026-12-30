import assert from 'node:assert/strict'
import test from 'node:test'
import { createMotion } from './web/motion.js'

function sequence(t, reduced = false) {
  const frames = []
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const motion = createMotion((mood) => frames.push(mood), { matches: reduced })
  motion.reset('searching')
  return { frames, motion, tick: (ms) => t.mock.timers.tick(ms) }
}

test('a single burst of 1000 rows plays one scan and one transfer', (t) => {
  const { frames, motion, tick } = sequence(t)
  motion.request('reading')
  for (let i = 0; i < 1000; i++) motion.request('extracting')
  motion.request('found')
  assert.deepEqual(frames, ['searching'])
  tick(720)
  assert.equal(frames.at(-1), 'reading')
  tick(900)
  assert.equal(frames.at(-1), 'extracting')
  tick(2100)
  assert.deepEqual(frames, ['searching', 'reading', 'extracting', 'found'])
})

test('page changes do not discard rows or restart the plug on each row', (t) => {
  const { frames, motion, tick } = sequence(t)
  motion.request('extracting')
  motion.request('reading')
  tick(720)
  tick(900)
  motion.request('extracting')
  tick(2100)
  motion.request('extracting')
  motion.request('reading')
  assert.deepEqual(frames, ['searching', 'reading', 'extracting', 'reading'])
  tick(900)
  motion.request('extracting')
  assert.equal(frames.at(-1), 'extracting')
})

test('cancel, error and a new search discard pending poses', (t) => {
  const { frames, motion, tick } = sequence(t)
  motion.request('extracting')
  motion.reset('rest')
  tick(3000)
  motion.reset('searching')
  motion.request('reading')
  motion.reset('unsure')
  tick(3000)
  motion.reset('searching')
  motion.request('extracting')
  motion.reset('searching')
  tick(3000)
  assert.deepEqual(frames, ['searching', 'rest', 'searching', 'unsure', 'searching', 'searching'])
})

test('reduced motion shows the current state immediately', (t) => {
  const { frames, motion } = sequence(t, true)
  motion.request('extracting')
  motion.request('found')
  assert.deepEqual(frames, ['searching', 'extracting', 'found'])
})
