import assert from 'node:assert/strict'
import test from 'node:test'
import { imageFor, previewURL } from './web/images.js'

const url = 'https://example.org/gallery/list'
const photo = 'https://images.unsplash.com/photo-id'

test('Lite and API use smaller variants while keeping exports and referral parameters intact', () => {
  const image_url = photo + '?ixid=one%2Btwo&w=1080&h=900'
  const fields = Object.freeze({ image_full: photo, image_url })
  assert.equal(imageFor({ url, fields }), image_url)
  const preview = new URL(previewURL(image_url, 160))
  assert.equal(preview.searchParams.get('w'), '160')
  assert.equal(preview.searchParams.has('h'), false)
  assert.equal(preview.searchParams.get('ixid'), 'one+two')
  assert.equal(fields.image_url, image_url)
  assert.equal(new URL(previewURL(photo, 1440)).searchParams.get('w'), '1440')
})

test('recognizes relative paths, common image fields and CSS sources', () => {
  assert.equal(imageFor({ url, fields: { image: '../photo.jpg' } }), 'https://example.org/photo.jpg')
  assert.equal(imageFor({ url, fields: { image_url: '//cdn.example.org/photo' } }), 'https://cdn.example.org/photo')
  assert.equal(imageFor({ url, fields: { href: 'photo.webp?w=500' } }), 'https://example.org/gallery/photo.webp?w=500')
  assert.equal(imageFor({ url, fields: { value: '/123' }, sources: { value: { attr: 'src' } } }), 'https://example.org/123')
})

test('never inserts credentials or non-web schemes as images', () => {
  for (const image_url of ['javascript:alert(1)', 'file:///p.jpg', 'data:image/png,x', 'https://a:b@example.org/photo', '', null, 'unknown']) {
    assert.equal(imageFor({ url, fields: { image_url } }), null)
  }
  assert.equal(imageFor({ url, fields: { page_url: 'https://unsplash.com/photos/123' } }), null)
})

test('signed and third-party image URLs arrive unchanged', () => {
  const signed = photo + '?ixlib=v1&w=80&s=123'
  assert.equal(previewURL(signed, 160), signed)
  const other = 'https://images.unsplash.com.example.org/item.jpg?v=x%2Fy+z&b=2'
  const request = new URL(previewURL(other, 160), url)
  assert.equal(request.pathname, '/api/preview')
  assert.equal(request.searchParams.get('url'), other)
})

test('Zara Home thumbnails keep the published asset path and timestamp', () => {
  const original = 'https://static.zarahome.net//assets/public/demo/photo.jpg?ts=12&f=auto&w=960'
  const thumb = new URL(previewURL(original, 160), url)
  assert.equal(thumb.pathname, '/api/preview')
  assert.equal(thumb.searchParams.get('url'), original.replace('w=960', 'w=160'))
  const signed = original + '&sig=abc'
  assert.equal(new URL(previewURL(signed, 160), url).searchParams.get('url'), signed)
})

test('preview a verified image when the image itself is the source', () => {
  const image_url = 'https://assets.example.org/picture.png'
  assert.equal(imageFor({ url: image_url, fields: { image_url }, sources: {image_url: {source: 'image'}} }), image_url)
})
