export const levelFor = (xp) => 1 + Math.floor(xp / 100)

// History v1 stored localized labels alongside provider names. Keep the
// original entries intact, including site names and extracted text.
const legacyOutcomes = new Map([
  ['Completado', 'Completed'],
  ['Detenido', 'Stopped'],
  ['En pausa', 'Paused'],
  ['Copia local', 'Local copy'],
])

export const outcomeLabel = (outcome) => legacyOutcomes.get(outcome) ?? outcome

// Every completed URL earns the same reward, regardless of its data source.
export function credit(pet, count, mode, { retroactive = false } = {}) {
  if (!Number.isInteger(count) || count < 1 || count > 1000) return
  const xp = 10 + Math.min(count * 5, 90)
  const food = 1 + Math.floor(count / 25)
  pet.records += count
  pet.runs++
  pet.xp += xp
  pet.food += food
  if (!retroactive) pet.energy = Math.max(0, pet.energy - 10)
  if (mode && !pet.modes.includes(mode)) pet.modes.push(mode)
  return { xp, food }
}

// Older versions skipped these two outcomes. Large results retain only
// their count. Save the migration marker and the balance in the same pet.
export function recoverCatalogRewards(pet, history) {
  if (pet.catalogRewardsRecovered) return
  const previous = { records: pet.records, xp: pet.xp, food: pet.food }
  for (const item of history) {
    const outcome = outcomeLabel(item.outcome)
    if (outcome === 'Unsplash Lite' || outcome === 'Local copy') {
      credit(pet, item.count, item.job?.mode, { retroactive: true })
    }
  }
  pet.catalogRewardsRecovered = true
  if (pet.records === previous.records) return
  return {
    count: pet.records - previous.records,
    xp: pet.xp - previous.xp,
    food: pet.food - previous.food,
  }
}

export function rewardText({ xp, food }) {
  return '+' + xp + ' XP · +' + food + (food === 1 ? ' serving' : ' servings')
}
