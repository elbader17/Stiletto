// A preview is derived from a record. Never rewrite fields in history or exports.
const imageKey = /^(?:image|img|photo|picture|imagen|thumbnail|thumb|cover|src|og:image)(?:_?(?:url|src|full))?$/i
const imagePath = /\.(?:avif|bmp|gif|jpe?g|png|webp)$/i
const cache = new WeakMap()

export function imageFor(row) {
  if (!cache.has(row)) cache.set(row, findImage(row))
  return cache.get(row)
}

function findImage({ fields, sources, url }) {
  // Prefer the display URL to e.g. the full-resolution version in the API.
  const keys = new Set(['image_url', 'image', 'photo_image_url', ...Object.keys(fields)])
  for (const key of keys) {
    const raw = fields[key]
    if (typeof raw !== 'string' || !raw.trim() || raw.length > 8192) continue
    const ref = raw.trim()
    const named = imageKey.test(key) || key === 'photo_image_url' || sources?.[key]?.attr === 'src'
    if (!named && (!imagePath.test(ref.split(/[?#]/, 1)[0]) || /\s/.test(ref))) continue
    try {
      const target = new URL(ref, url)
      if (!/^https?:$/.test(target.protocol) || target.username || target.password) continue
      if (!/^(?:https?:|\/|\.\.?\/)/i.test(ref) && !imagePath.test(target.pathname)) continue
      if (target.href !== url || sources?.[key]?.source === 'image') return target.href
    } catch {}
  }
  return null
}

export function previewURL(original, width) {
  const target = new URL(original)
  const params = target.searchParams
  const signed = [...params.keys()].some((key) => /^(s|sig|signature|x-amz-signature)$/i.test(key))
  // Hotlink Unsplash photos with their identifiers. Leave signed variants intact.
  if (target.origin === 'https://images.unsplash.com' || target.origin === 'https://plus.unsplash.com') {
    if (target.hostname === 'images.unsplash.com' && !signed) {
      params.set('w', String(width))
      params.set('fit', 'max')
      params.set('auto', 'format')
      params.set('q', width > 500 ? '82' : '72')
      params.delete('h')
    }
    return target.href
  }
  if (target.origin === 'https://static.zarahome.net' && !signed && /^\/+assets\/public\//.test(target.pathname)) {
    params.set('w', String(width))
    return '/api/preview?url=' + encodeURIComponent(target.href)
  }
  return '/api/preview?url=' + encodeURIComponent(original)
}
