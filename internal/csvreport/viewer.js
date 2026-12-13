(() => {
  'use strict';
  const byId = id => document.getElementById(id);
  const headers = JSON.parse(byId('fields').textContent);
  const rows = JSON.parse(byId('rows').textContent);
  const pageSize = 20;
  const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
  const numeric = /^[+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?$/i;
  const keys = headers.map(name => name.replace(/([a-z])([A-Z])/g, '$1_$2').toLowerCase());
  const titleIndex = keys.findIndex(key => ['item_label', 'title', 'name', 'product_name', 'headline'].includes(key));
  const sourceIndex = Math.max(keys.lastIndexOf('source_url'), keys.findLastIndex(key => /^_+source_url$/.test(key)));
  const thumbField = /(?:^|[^a-z])(?:images?|photos?|thumbnails?|pictures?|img|gallery|src)(?:$|[^a-z])/;
  const picturePath = /\.(?:avif|bmp|gif|jpe?g|png|svg|webp)$/i;
  let filtered = rows, page = 0, sorted = -1, direction = 1;

  function element(tag, text, className) {
    const el = document.createElement(tag);
    if (text !== undefined) el.textContent = text;
    if (className) el.className = className;
    return el;
  }
  function webURL(value) {
    try {
      const url = new URL(value);
      if (['https:', 'http:'].includes(url.protocol) && !url.username && !url.password) return url;
    } catch {}
    return null;
  }
  function imageURL(value, named, source) {
    if (typeof value !== 'string') return null;
    value = value.trim();
    if (!value || /[\x00-\x1f\\]/.test(value)) return null;
    if (/^data:image\/(?:png|jpeg|gif|webp|avif);base64,[a-z\d+/=]+$/i.test(value)) return value;
    let url = webURL(value.startsWith('//') ? 'https:' + value : value);
    if (url) return named || picturePath.test(url.pathname) ? url.href : null;
    if (/^[a-z][a-z\d+.-]*:/i.test(value) || value.startsWith('//')) return null;
    if (!picturePath.test(value.split(/[?#]/)[0])) return null;
    if (value.startsWith('/')) return source ? new URL(value, source).href : null;
    // Explicit relative paths belong to the CSV. Other scraped paths use the source page if known.
    return new URL(value, value.startsWith('.') || !source ? document.baseURI : source).href;
  }
  function images(value, key, source) {
    const named = thumbField.test(key) && !/(?:alt|caption|count|description)$/.test(key);
    let candidates = [value];
    if (named && value.trimStart().startsWith('[')) {
      try {
        const list = JSON.parse(value);
        if (Array.isArray(list)) candidates = list.map(item => typeof item === 'string' ? item : item?.url || item?.src);
      } catch {}
    }
    return [...new Set(candidates.map(v => imageURL(v, named, source)).filter(Boolean))];
  }
  const dialog = byId('preview');
  byId('close').onclick = () => dialog.close();
  dialog.addEventListener('click', event => { if (event.target === dialog) dialog.close(); });
  dialog.addEventListener('close', () => byId('full-image').removeAttribute('src'));

  function thumbnail(url, label) {
    const button = element('button', undefined, 'thumb');
    button.type = 'button';
    button.setAttribute('aria-label', 'Preview image: ' + label);
    const image = element('img');
    image.alt = label;
    image.loading = 'lazy';
    image.referrerPolicy = 'no-referrer';
    image.onerror = () => button.replaceWith(element('span', 'Image unavailable', 'image-fallback'));
    image.src = url;
    button.append(image);
    button.onclick = () => {
      byId('preview-title').textContent = label;
      byId('full-image').alt = label;
      byId('full-image').src = url;
      byId('original').href = url;
      dialog.showModal();
    };
    return button;
  }
  function fillCell(cell, value, index, row) {
    if (!value) {
      cell.classList.add('missing');
      cell.textContent = '—';
      return;
    }
    const urls = images(value, keys[index], webURL(row[sourceIndex]));
    if (urls.length) {
      const group = element('div', undefined, 'thumbs');
      for (const url of urls) group.append(thumbnail(url, row[titleIndex] || headers[index]));
      cell.append(group);
      return;
    }
    const url = webURL(value);
    if (url) {
      const a = element('a', url.host + ' ↗', 'cell-link');
      a.href = url.href;
      a.title = value;
      a.setAttribute('aria-label', value);
      a.target = '_blank';
      a.rel = 'noopener noreferrer';
      cell.append(a);
    } else cell.textContent = value;
  }

  const columns = byId('columns');
  headers.forEach((name, index) => {
    const th = element('th');
    th.scope = 'col';
    th.title = name;
    const display = name.replace(/([a-z])([A-Z])/g, '$1 $2').replace(/[_-]+/g, ' ').trim();
    const button = element('button', display ? display[0].toUpperCase() + display.slice(1) : 'Column ' + (index + 1));
    const arrow = element('span', '↕', 'arrow');
    arrow.setAttribute('aria-hidden', 'true');
    button.append(arrow);
    button.onclick = () => {
      direction = sorted === index ? -direction : 1;
      sorted = index;
      update();
    };
    th.append(button);
    columns.append(th);
  });

  function paint() {
    const start = page * pageSize;
    const fragment = document.createDocumentFragment();
    for (const row of filtered.slice(start, start + pageSize)) {
      const tr = element('tr');
      row.forEach((value, index) => {
        const td = element('td');
        if (index === titleIndex) td.className = 'primary';
        fillCell(td, value, index, row);
        tr.append(td);
      });
      fragment.append(tr);
    }
    byId('body').replaceChildren(fragment);
    const pages = Math.max(1, Math.ceil(filtered.length / pageSize));
    byId('previous').disabled = page === 0;
    byId('next').disabled = page + 1 === pages;
    byId('page').textContent = (page + 1) + ' / ' + pages;
    byId('range').textContent = filtered.length ? (start + 1) + '–' + Math.min(start + pageSize, filtered.length) + ' of ' + filtered.length.toLocaleString() : '0 records';
    byId('empty').hidden = filtered.length > 0;
    byId('empty').textContent = rows.length ? 'No records match your search.' : 'This export contains no records.';
  }
  function update() {
    const query = byId('search').value.trim().toLowerCase();
    filtered = query ? rows.filter(row => row.some(v => v.toLowerCase().includes(query))) : rows;
    if (sorted >= 0) {
      const isNumeric = rows.every(row => !row[sorted] || numeric.test(row[sorted]));
      filtered = filtered.slice().sort((a, b) => {
        const left = a[sorted], right = b[sorted];
        const difference = isNumeric && left && right ? Number(left) - Number(right) : 0;
        return direction * (difference || collator.compare(left, right));
      });
    }
    Array.from(columns.children).forEach((th, i) => {
      if (i === sorted) th.setAttribute('aria-sort', direction === 1 ? 'ascending' : 'descending');
      else th.removeAttribute('aria-sort');
      th.querySelector('.arrow').textContent = i === sorted ? (direction === 1 ? '↑' : '↓') : '↕';
    });
    page = 0;
    paint();
  }
  byId('search').addEventListener('input', update);
  byId('previous').onclick = () => { page--; paint(); };
  byId('next').onclick = () => { page++; paint(); };
  byId('total').textContent = rows.length.toLocaleString();
  paint();
})();
