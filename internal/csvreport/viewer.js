(() => {
  'use strict';
  const byId = id => document.getElementById(id);
  const headers = JSON.parse(byId('fields').textContent);
  const rows = JSON.parse(byId('rows').textContent);
  const report = JSON.parse(byId('report').textContent) || {};
  const rowIds = new Map(rows.map((row, i) => [row, i]));
  const thumbs = new Map(Object.entries(report.bundle?.thumbnails || {}).map(([k,v]) => [new URL(k, document.baseURI).href,v]));
  const localImages = new Set((report.bundle?.images || []).map(x => x.path));
  let view = 'records';
  const collection = report.bundle?.collection;
  const changed = new Set((report.changes || []).map(c => c.key));
  const filter = byId('filter');
  if (!report.keys) {
    filter.querySelector('[value="changed"]').remove();
    filter.querySelector('[value="review"]').remove();
  }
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
    if (report.offline && !localImages.has(value)) return null;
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
    if ((named || report.offline) && value.trimStart().startsWith('[')) {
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
    image.src = thumbs.get(url) || url;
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
    const id = rowIds.get(row);
    const evidence = report.evidence?.[id]?.[headers[index]];
    if (evidence) cell.title = [evidence.source, evidence.selector, evidence.attr, evidence.observed_at].filter(Boolean).join(' · ');
    const urls = report.noImages?.[id] ? [] : images(value, keys[index], webURL(row[sourceIndex]));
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

  function photos(row) {
    if (report.noImages?.[rowIds.get(row)]) return [];
    return [...new Set(row.flatMap((v,i) => images(v, keys[i], webURL(row[sourceIndex]))))];
  }
  function card(row) {
    const article = element('article');
    const id = rowIds.get(row);
    const label = row[titleIndex] || row[keys.indexOf('sku')] || 'Record ' + (id + 1);
    const group = element('div', undefined, 'thumbs');
    for (const url of photos(row)) group.append(thumbnail(url, label));
    article.append(group, element('h3', label));
    const details = ['sku','model','price','currency'].map(k => row[keys.indexOf(k)]).filter(Boolean);
    if (details.length) article.append(element('p', details.join(' · ')));
    return article;
  }
  function paint() {
    const start = page * pageSize;
    const fragment = document.createDocumentFragment();
    for (const row of filtered.slice(start, start + pageSize)) {
      if (view === 'gallery') { fragment.append(card(row)); continue; }
      const tr = element('tr');
      row.forEach((value, index) => {
        const td = element('td');
        if (index === titleIndex) td.className = 'primary';
        fillCell(td, value, index, row);
        tr.append(td);
      });
      fragment.append(tr);
    }
    byId(view === 'gallery' ? 'gallery' : 'body').replaceChildren(fragment);
    const pages = Math.max(1, Math.ceil(filtered.length / pageSize));
    byId('previous').disabled = page === 0;
    byId('next').disabled = page + 1 === pages;
    byId('page').textContent = (page + 1) + ' / ' + pages;
    byId('range').textContent = filtered.length ? (start + 1) + '–' + Math.min(start + pageSize, filtered.length) + ' of ' + filtered.length.toLocaleString() : '0 records';
    byId('empty').hidden = filtered.length > 0;
    if (view === 'gallery' && collection?.restricted && collection.found === collection.restricted) {
      byId('empty').textContent = 'All ' + collection.found + ' image URLs were restricted. See Overview for the reasons.';
      return;
    }
    byId('empty').textContent = view === 'gallery' ? 'No matching photos. Check the image fields or clear your search.' : rows.length ? 'No records match these filters.' : 'This export contains no records.';
  }
  function update() {
    const query = byId('search').value.trim().toLowerCase();
    filtered = query ? rows.filter(row => row.some(v => v.toLowerCase().includes(query))) : rows;
    if (filter.value === 'with') filtered = filtered.filter(row => photos(row).length);
    if (filter.value === 'missing') filtered = filtered.filter(row => !photos(row).length);
    if (filter.value === 'changed') filtered = filtered.filter(row => changed.has(report.keys[rowIds.get(row)]));
    if (filter.value === 'review') filtered = filtered.filter(row => ['stale','unverified'].includes(report.status[rowIds.get(row)]));
    if (view === 'gallery') filtered = filtered.filter(row => photos(row).length);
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
  const insights = byId('insights');
  function table(names, data, empty) {
    if (!data.length) { insights.append(element('p', empty, 'empty')); return; }
    const container = element('div', undefined, 'table-scroll');
    const grid = element('table'), head = grid.createTHead().insertRow(), body = grid.createTBody();
    names.forEach(name => head.append(element('th', name)));
    for (const row of data) {
      const tr = body.insertRow();
      row.forEach(value => { tr.insertCell().textContent = value ?? '—'; });
    }
    container.append(grid);
    insights.append(container);
  }
  function overview() {
    const counters = element('dl');
    const count = rows.filter(row => photos(row).length).length;
    const metrics = [['With photos', count], ['Image coverage', rows.length ? (count * 100 / rows.length).toFixed(1) + '%' : '—']];
    if (report.status) metrics.unshift(['Verified',report.status.filter(v => v === 'verified').length]);
    if (report.quality) metrics.push(['Duplicate keys',report.quality.duplicate_keys],['Conflicting keys',report.quality.conflicting_keys]);
    for (const [name,value] of metrics) {
      const block = element('div');
      block.append(element('dt',name),element('dd',value));
      counters.append(block);
    }
    insights.append(counters);
    for (const issue of report.quality?.issues || []) insights.append(element('p',issue,'warning'));
    if (collection) {
      insights.append(element('h2','Latest image collection'));
      const counts = ['found','downloaded','cached','restricted','failed','limited'];
      table(['Unique URLs','Downloaded','From cache','Restricted','Failed','Over limit'],[counts.map(name => collection[name])]);
      for (const [reason, total] of Object.entries(collection.reasons || {})) {
        insights.append(element('p', total + ' × ' + reason, 'warning'));
      }
    }
    insights.append(element('h2','Field coverage'));
    headers.forEach((name,i) => {
      const n = rows.filter(row => row[i].trim()).length;
      const pct = rows.length ? n * 100 / rows.length : 0;
      const line = element('div',undefined,'coverage');
      const bar = element('progress');
      bar.max = 100;
      bar.value = pct;
      bar.setAttribute('aria-label', name);
      line.append(element('span',name),bar,element('span',pct.toFixed(1)+'%'));
      insights.append(line);
    });
  }
  function details() {
    insights.replaceChildren();
    if (view === 'overview') return overview();
    if (view === 'changes') {
      insights.append(element('h2','Latest traversal'));
      const index = new Map((report.keys || []).map((key,i) => [key,i]));
      const changes = (report.changes || []).map(c => {
        const row = rows[index.get(c.key)];
        return [c.action, row?.[titleIndex] || row?.[keys.indexOf('sku')] || c.key.slice(0,12), c.url, c.at];
      });
      table(['Change','Record','Source','Observed at'], changes, report.changes ? 'No changes in this traversal.' : 'No change history in this file.');
    } else {
      insights.append(element('h2','Source observations'));
      const sources = (report.sources || []).map(s => [s.url,s.outcome || '—',s.classification,s.status || '—',s.records,s.observed_at,[s.reason, s.recommended_action].filter(Boolean).join(". ") || "—"]);
      if (!sources.length && sourceIndex >= 0) {
        const counts = new Map();
        rows.forEach(row => counts.set(row[sourceIndex],(counts.get(row[sourceIndex]) || 0)+1));
        for (const [url,n] of counts) if (url) sources.push([url,'—','—','—',n,'—','—']);
      }
      table(['Source','Outcome','Access','HTTP','Records','Observed at','Guidance'], sources, 'No source information in this file.');
    }
  }
  const buttons = [...byId('views').querySelectorAll('button')];
  for (const button of buttons) button.onclick = () => {
    view = button.dataset.view;
    for (const tab of buttons) tab.setAttribute('aria-pressed', tab === button);
    const data = view === 'records' || view === 'gallery';
    byId('data').hidden = !data;
    insights.hidden = data;
    byId('records').hidden = view !== 'records';
    byId('gallery').hidden = view !== 'gallery';
    byId('records-title').textContent = button.textContent;
    if (view === 'gallery' && filter.value === 'missing') filter.value = '';
    filter.querySelector('[value="missing"]').disabled = view === 'gallery';
    if (data) update(); else details();
  };
  filter.onchange = update;
  byId('search').addEventListener('input', update);
  byId('previous').onclick = () => { page--; paint(); };
  byId('next').onclick = () => { page++; paint(); };
  byId('total').textContent = rows.length.toLocaleString();
  paint();
})();
