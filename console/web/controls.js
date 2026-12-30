const paths = {
  enter: 'M20 5v10H4m5-5-5 5 5 5',
  food: 'M3 12c4-7 10-7 14 0 1-2 2-3 4-4v8c-2-1-3-2-4-4-4 7-10 7-14 0z M8 11h.1',
  claws: 'M3 18 7 8l4-4zm5 2 4-11 5-6zm6-1 4-10 4-4z',
  bolt: 'M14 2 4 14h7l-1 8 10-12h-7z',
  star: 'M12 2l3 6 7 1-5 5 1 7-6-3-6 3 1-7-5-5 7-1z',
  console: 'M4 4h16a2 2 0 012 2v12a2 2 0 01-2 2H4a2 2 0 01-2-2V6a2 2 0 012-2z M6 9l3 3-3 3m6 0h5',
  history: 'M3 11a9 9 0 1 1 2.3 7M3 5v6h6m3-4v6l3 2',
  trophy:
    'M7 3h10v6a5 5 0 01-10 0zM7 5H3v2a5 5 0 005 5m9-7h4v2a5 5 0 01-5 5m-4 2v4m-5 3h10m-8 0l2-3h2l2 3',
  settings:
    'M10 2h4l.7 2.5 2 .9 2.4-1.2 2.5 3.6L20 10v4l1.6 2.2-2.5 3.6-2.4-1.2-2 .9L14 22h-4l-.7-2.5-2-.9-2.4 1.2-2.5-3.6L4 14v-4L2.4 7.8l2.5-3.6 2.4 1.2 2-.9zM15.5 12a3.5 3.5 0 11-7 0 3.5 3.5 0 017 0z',
  mute: 'M11 4 6 9H3v6h3l5 5zM16 10l5 5m-5 0 5-5',
  sound: 'M11 4 6 9H3v6h3l5 5zM15 9q3 3 0 6m3-9q6 6 0 12',
  pencil: 'M4 16 16 4q1-1 2 0l2 2q1 1 0 2L8 20l-5 1zM14 6l4 4',
  link: 'M10 13a5 5 0 007.5.5l3-3a5 5 0 00-7-7L12 5m2 6a5 5 0 00-7.5-.5l-3 3a5 5 0 007 7L12 19',
  down: 'M6 9l6 6 6-6',
  right: 'M9 6l6 6-6 6',
  spark: 'M10 4c0 5-2 8-8 9 6 1 8 3 8 9 1-6 3-8 9-9-6-1-8-4-9-9zm8-2v6m-3-3h6',
  play: 'M6 4v16l14-8z',
  stop: 'M5 5h14v14H5z',
  terminal: 'M4 5l7 7-7 7m9 0h7',
  trash: 'M3 6h18M9 6V3h6v3m4 0-1 15H6L5 6m5 4v7m4-7v7',
  data: 'M3 6a9 3.5 0 1018 0A9 3.5 0 103 6m0 0v12a9 3.5 0 0018 0V6M3 12a9 3.5 0 0018 0',
  download: 'M12 3v12m-5-5 5 5 5-5M4 15v5h16v-5',
  close: 'M6 6l12 12m-12 0L18 6',
  full: 'M4 9V4h5m6 0h5v5m0 6v5h-5m-6 0H4v-5',
  check: 'M4 12l5 5L20 6',
  table: 'M3 4h18v16H3zM3 9h18m-18 5h18M10 9v11',
  code: 'M9 4H7Q5 4 5 7v3l-2 2 2 2v3q0 3 2 3h2m6-16h2q2 0 2 3v3l2 2-2 2v3q0 3-2 3h-2',
  flask: 'M9 3h6M10 3v7l-6 9q-1 2 2 2h12q3 0 2-2l-6-9V3M8 14h8',
  plus: 'M12 5v14M5 12h14',
  copy: 'M9 9h11v12H9zM15 5V3H4v12h1',
  image: 'M3 3h18v18H3zM3 18l6-6 4 4 4-5 4 5M8 7h1v1H8z',
  list: 'M8 5h13M8 12h13M8 19h13M3 5h1m-1 7h1m-1 7h1',
  refresh: 'M3 11a9 9 0 1 1 2.3 7M3 5v6h6',
}
export function icon(name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('aria-hidden', 'true')
  const fill = name === 'stop' ? 'currentColor' : 'none'
  svg.innerHTML = `<path d="${paths[name]}" fill="${fill}" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" stroke-width="1.8"/>`
  return svg
}
for (const el of document.querySelectorAll('i[data-i]')) el.replaceWith(icon(el.dataset.i))
