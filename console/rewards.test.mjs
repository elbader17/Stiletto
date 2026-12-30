import assert from 'node:assert/strict'
import test from 'node:test'
import { credit, levelFor, outcomeLabel, recoverCatalogRewards, rewardText } from './web/rewards.js'

function initial() {
  return { records: 0, runs: 0, xp: 0, food: 2, modes: [], energy: 80 }
}

test('history v1 shows English outcomes and preserves provider names', () => {
  assert.deepEqual(
    ['Completado', 'Detenido', 'En pausa', 'Copia local', 'Completed', 'example.org'].map(outcomeLabel),
    ['Completed', 'Stopped', 'Paused', 'Local copy', 'Completed', 'example.org'],
  )
})

test('1000 rows earn one level and 41 servings', () => {
  const pet = initial()
  const earned = credit(pet, 1000, 'auto')
  assert.equal(rewardText(earned), '+100 XP · +41 servings')
  assert.equal(levelFor(pet.xp), 2)
  assert.deepEqual(pet, { records: 1000, runs: 1, xp: 100, food: 43, modes: ['auto'], energy: 70 })
})

test('recover only missed rewards, including summaries, exactly once across reloads', () => {
  const pet = initial()
  credit(pet, 8, 'auto')
  const history = [
    { outcome: 'Unsplash Lite', count: 1000, job: { mode: 'auto' } },
    { outcome: 'Copia local', count: 25, job: { mode: 'images' } },
    { outcome: 'Completado', count: 8 },
    { outcome: 'Error', count: 5 },
    { outcome: 'Detenido', count: 9 },
    { outcome: 'Unsplash Lite', count: 0 },
  ]
  assert.deepEqual(recoverCatalogRewards(pet, history), { count: 1025, xp: 200, food: 43 })
  assert.equal(pet.energy, 70)
  assert.equal(pet.xp, 250)
  assert.equal(pet.food, 46)
  assert.equal(pet.records, 1033)
  assert.equal(pet.runs, 3)
  assert.deepEqual(pet.modes, ['auto', 'images'])
  const restored = JSON.parse(JSON.stringify(pet))
  assert.equal(recoverCatalogRewards(restored, history), undefined)
  assert.deepEqual(restored, pet)
})

test('a new profile does not retroactively credit future runs', () => {
  const pet = initial()
  recoverCatalogRewards(pet, [])
  credit(pet, 24, 'auto')
  recoverCatalogRewards(pet, [{ outcome: 'Unsplash Lite', count: 24 }])
  assert.equal(pet.runs, 1)
  assert.equal(pet.food, 3)
  assert.equal(pet.xp, 100)
})

test('empty or invalid record counts leave the pet alone', () => {
  const pet = initial()
  for (const count of [0, -1, 0.1, 1001, NaN, undefined]) credit(pet, count, 'auto')
  assert.deepEqual(pet, initial())
})
