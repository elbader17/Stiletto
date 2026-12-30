// A whole page can arrive in one network chunk. Hold poses, never the data.
// Coalesce page changes and remember at most one transfer, even for 1000 rows.
const minimum = { searching: 720, reading: 900, extracting: 2100 }

export function createMotion(draw, reducedMotion) {
  let active, target, timer, pendingRows

  function advance() {
    if (reducedMotion?.matches) {
      clearTimeout(timer)
      timer = null
      pendingRows = false
    } else if (timer) return
    let next = target
    if (pendingRows) {
      next = active === 'searching' ? 'reading' : 'extracting'
      if (next === 'extracting') pendingRows = false
    }
    if (active === next) return
    active = next
    draw(active)
    if (minimum[active] && !reducedMotion?.matches) {
      timer = setTimeout(() => {
        timer = null
        advance()
      }, minimum[active])
    }
  }

  return {
    reset(mood) {
      clearTimeout(timer)
      timer = active = null
      pendingRows = false
      target = mood
      advance()
    },
    request(mood) {
      target = mood
      if (mood === 'extracting' && active !== 'extracting') pendingRows = true
      advance()
    },
  }
}
