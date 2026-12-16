(() => {
  'use strict';
  const byId = id => document.getElementById(id);
  function read(id) {
    const node = byId(id);
    const value = JSON.parse(node.textContent);
    node.remove();
    return value;
  }
  const headers = read('fields');
  const rows = read('rows');
  const report = read('report') || {};
  const collection = report.bundle?.collection;
  const localImages = new Set((report.bundle?.images || []).map(x => x.path));
  const thumbs = new Map(Object.entries(report.bundle?.thumbnails || {}).map(([k,v]) => [new URL(k, document.baseURI).href,v]));
  const changed = new Set((report.changes || []).map(c => c.key));
  const keys = headers.map(name => name.replace(/([a-z])([A-Z])/g, '$1_$2').replace(/[\s-]+/g,'_').toLowerCase());
  const labels = headers.map((name,i) => {
    const words = name.replace(/([a-z])([A-Z])/g, '$1 $2').replace(/[_-]+/g, ' ').trim()
      .replace(/\b(url|sku|id|usd|gbp|eur|cad|utc|isbn|api)\b/gi, word => word.toUpperCase());
    return words ? words[0].toUpperCase() + words.slice(1) : 'Column ' + (i+1);
  });
  const compact = window.matchMedia('(max-width: 700px)');
  const titleIndex = keys.findIndex(k => ['item_label','title','name','product_name','headline'].includes(k));
  const sourceIndex = keys.findLastIndex(k => /^_*source_url$/.test(k));
  const skuIndex = keys.findIndex(k => ['sku','model','model_or_sku','id'].includes(k));
  const imageKey = /(?:^|_)(?:images?|photos?|thumbnails?|pictures?|img|gallery|src)(?:_(?:urls?|src|link|path))?(?:_?\d+)?$/;
  const picturePath = /\.(?:avif|bmp|gif|jpe?g|png|svg|webp)$/i;
  const isImage = keys.map(k => imageKey.test(k));
  const originalImage = keys.map(k => /^(?:original_(?:image|photo)|(?:image|photo)_(?:source|original))_url$/.test(k));
  const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
  const numeric = /^[+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?$/i;
  const fieldIds = headers.map((_,i) => i);
  const allRows = rows.map((_,i) => i);
  const number = n => n.toLocaleString('en');
  const filter = byId('filter'), search = byId('search'), field = byId('field');
  const columns = byId('columns'), insights = byId('insights');
  const detail = byId('detail'), preview = byId('preview');
  let view = 'records', page = 0, pageSize = 20, sorted = -1, direction = 1;
  let filtered = allRows, current = 0;

  function element(tag, text, className) {
    const el = document.createElement(tag);
    if (text !== undefined) el.textContent = text;
    if (className) el.className = className;
    return el;
  }
  function icon(name) {
    const svg = document.createElementNS('http://www.w3.org/2000/svg','svg');
    const use = document.createElementNS(svg.namespaceURI,'use');
    use.setAttribute('href','#i-'+name);
    svg.setAttribute('aria-hidden','true');
    svg.append(use);
    return svg;
  }
  function action(name, label, fn) {
    const button = element('button', undefined, 'icon');
    button.setAttribute('aria-label', label);
    button.title = label;
    button.append(icon(name));
    button.onclick = fn;
    return button;
  }
  function labelFor(id) {
    const row = rows[id];
    return row[titleIndex] || row[skuIndex] || 'Record ' + number(id+1);
  }
  function webURL(value) {
    if (!value || !/^https?:\/\//i.test(value.trim())) return null;
    try {
      const url = new URL(value);
      if (!url.username && !url.password) return url;
    } catch {}
    return null;
  }
  function link(url, text = url.host) {
    const a = element('a', undefined, 'cell-link');
    a.href = url.href;
    a.title = url.href;
    a.setAttribute('aria-label', url.href);
    a.target = '_blank';
    a.rel = 'noopener noreferrer';
    a.append(element('span', text), icon('open'));
    return a;
  }

  // Resolve images once per record. Offline reports only use manifest entries.
  function imageURL(value, named, source) {
    if (typeof value !== 'string') return null;
    value = value.trim();
    if (!value || /[\x00-\x1f\\]/.test(value) || (report.offline && !localImages.has(value))) return null;
    if (/^data:image\/(?:png|jpeg|gif|webp|avif);base64,[a-z\d+/=]+$/i.test(value)) return value;
    const url = webURL(value.startsWith('//') ? 'https:' + value : value);
    if (url) return named || picturePath.test(url.pathname) ? url.href : null;
    if (/^[a-z][a-z\d+.-]*:/i.test(value) || value.startsWith('//') || !picturePath.test(value.split(/[?#]/)[0])) return null;
    if (value.startsWith('/') && !source) return null;
    try {
      return new URL(value, value.startsWith('.') || !source ? document.baseURI : source).href;
    } catch { return null; }
  }
  const pictures = new Map();
  const photoColumns = new Set();
  const coverage = headers.map(() => 0);
  const numbers = headers.map(() => true);
  for (const [id,row] of rows.entries()) {
    let source, found;
    row.forEach((value, i) => {
      if (!value.trim()) return;
      coverage[i]++;
      if (numbers[i] && !numeric.test(value)) numbers[i] = false;
      if (report.noImages?.[id]) return;
      const named = isImage[i];
      if (!named && !(report.offline && (value.startsWith('[') || localImages.has(value))) && !/^(?:data:image\/)|\.(?:avif|bmp|gif|jpe?g|png|svg|webp)(?:[?#]|\s*$)/i.test(value.trim())) return;
      let candidates = [value];
      if ((named || report.offline) && value.trimStart().startsWith('[')) {
        try {
          const list = JSON.parse(value);
          if (Array.isArray(list)) candidates = list.map(item => typeof item === 'string' ? item : item?.url || item?.src);
        } catch {}
      }
      if (source === undefined) source = webURL(row[sourceIndex]);
      const urls = [...new Set(candidates.map(v => imageURL(v, named, source)).filter(Boolean))];
      if (!urls.length) return;
      if (!found) found = new Map();
      found.set(i, urls);
    });
    if (!found) continue;
    // A publisher's original URL is provenance when a copy is available.
    // Keep that link in the record without downloading a duplicate.
    if ([...found.keys()].some(i => !originalImage[i])) {
      for (const i of found.keys()) if (originalImage[i]) found.delete(i);
    }
    for (const i of found.keys()) photoColumns.add(i);
    pictures.set(id, found);
  }
  const photoIndex = fieldIds.find(i => isImage[i] && photoColumns.has(i)) ?? photoColumns.values().next().value;
  function photos(id) {
    const found = pictures.get(id);
    if (!found) return [];
    return [...new Set([...(found.get(photoIndex) || []), ...Array.from(found.values()).flat()])];
  }

  // Favor identifying fields on wide exports. The CSV and record detail always
  // retain every field in its original order.
  const priority = [photoIndex, titleIndex];
  if (headers.length > 9) {
    priority.push(skuIndex, ...fieldIds.filter(i => coverage[i] && /^(category|availability|status|(?:indexed_)?price(?:_\w+)?)$/.test(keys[i])));
    if (sourceIndex >= 0) priority.push(sourceIndex);
    priority.push(...fieldIds.filter(i => coverage[i]));
  }
  const order = [...new Set([...priority.filter(i => i >= 0), ...fieldIds])];
  const defaults = headers.length > 9 ? order.slice(0, 7) : order;
  let visible = new Set(defaults);
  const choices = fieldIds.map(i => {
    field.add(new Option(labels[i],i));
    byId('sort-by').add(new Option(labels[i],i));
    const label = element('label');
    const input = element('input');
    input.type = 'checkbox';
    input.onchange = () => {
      if (input.checked) visible.add(i);
      else visible.delete(i);
      refreshColumns();
    };
    label.title = headers[i];
    label.append(input, element('span',labels[i]));
    byId('choices').append(label);
    return input;
  });
  const isNumber = i => numbers[i] && coverage[i] > 0;
  function sortIndicators() {
    for (const th of columns.querySelectorAll('th[data-index]')) {
      const active = Number(th.dataset.index) === sorted;
      if (active) th.setAttribute('aria-sort', direction === 1 ? 'ascending' : 'descending');
      else th.removeAttribute('aria-sort');
      const arrow = th.querySelector('svg');
      arrow.querySelector('use').setAttribute('href',active ? '#i-up' : '#i-order');
      arrow.classList.toggle('back',active && direction < 0);
    }
    byId('sort-by').value = sorted === -1 ? '' : String(sorted);
    byId('direction').value = String(direction);
    byId('direction').disabled = sorted === -1;
    byId('order').classList.toggle('active',sorted !== -1);
  }
  function refreshColumns() {
    columns.replaceChildren();
    for (const i of order) {
      choices[i].checked = visible.has(i);
      choices[i].disabled = visible.size === 1 && visible.has(i);
      if (!visible.has(i)) continue;
      const th = element('th');
      th.dataset.index = i;
      th.scope = 'col';
      th.title = headers[i];
      if (isNumber(i)) th.classList.add('number');
      const button = element('button');
      const name = element('span',i === photoIndex && isImage[i] ? 'Image' : labels[i]);
      button.append(name,icon('order'));
      button.onclick = () => {
        if (sorted === i && direction === -1) {
          sorted = -1;
          direction = 1;
        } else {
          direction = sorted === i ? -1 : 1;
          sorted = i;
        }
        update();
      };
      th.append(button);
      columns.append(th);
    }
    const end = element('th',undefined,'row-end');
    end.setAttribute('aria-label','Record details');
    columns.append(end);
    byId('visible-count').hidden = visible.size === headers.length;
    byId('visible-count').textContent = visible.size + '/' + headers.length;
    byId('all').disabled = visible.size === headers.length;
    byId('choose').disabled = !headers.length;
    if (sorted !== -1 && !visible.has(sorted)) {
      sorted = -1;
      return update();
    }
    sortIndicators();
    paint();
  }
  byId('all').onclick = () => { visible = new Set(fieldIds); refreshColumns(); };
  byId('restore').onclick = () => { visible = new Set(defaults); refreshColumns(); };
  byId('sort-by').onchange = event => {
    sorted = event.target.value === '' ? -1 : Number(event.target.value);
    direction = 1;
    update();
  };
  byId('direction').onchange = event => { direction = Number(event.target.value); update(); };

  function thumbnail(url, id, count = 1) {
    const button = element('button', undefined, 'thumb');
    const name = labelFor(id);
    button.setAttribute('aria-label', 'Preview image: ' + name);
    const image = element('img');
    image.alt = name;
    image.loading = 'lazy';
    image.decoding = 'async';
    image.referrerPolicy = 'no-referrer';
    let fallback = thumbs.get(url);
    image.onerror = () => {
      if (fallback) {
        fallback = null;
        image.src = url;
        return;
      }
      button.classList.add('unavailable');
      button.replaceChildren(icon('image'),element('span','Image unavailable'));
    };
    image.src = fallback || url;
    button.append(image);
    if (count > 1) button.append(element('span','+' + (count-1),'badge'));
    button.onclick = () => showImage(id, url);
    return button;
  }
  function fillCell(cell, value, i, id) {
    if (!value) {
      cell.classList.add('missing');
      cell.textContent = '—';
      return;
    }
    const evidence = report.evidence?.[id]?.[headers[i]];
    if (evidence) cell.title = [evidence.source,evidence.selector,evidence.attr,evidence.observed_at].filter(Boolean).join(' · ');
    const urls = pictures.get(id)?.get(i);
    if (urls) {
      cell.append(thumbnail(urls[0],id,urls.length));
      return;
    }
    const url = webURL(value);
    if (url) {
      cell.append(link(url));
      return;
    }
    const stars = /^star-rating (One|Two|Three|Four|Five)$/i.exec(value);
    if (keys[i] === 'rating' && stars) {
      const n = ['one','two','three','four','five'].indexOf(stars[1].toLowerCase())+1;
      const rating = element('span',undefined,'rating');
      rating.setAttribute('role','img');
      rating.setAttribute('aria-label',n + ' out of 5');
      rating.title = value;
      for (let j=0; j<5; j++) {
        const star = icon('star');
        if (j < n) star.classList.add('filled');
        rating.append(star);
      }
      cell.append(rating);
      return;
    }
    const text = element('span',value,'value');
    if (/^(availability|status|in_stock)$/.test(keys[i])) {
      if (/^(in stock|available|verified|true)$/i.test(value)) text.classList.add('good');
      if (/^(out of stock|unavailable|unverified|false|stale)$/i.test(value)) text.classList.add('attention');
    }
    cell.append(text);
  }
  const priceIndex = keys.findIndex(k => /^(indexed_)?price(_(min|[a-z]{3}))?$/.test(k));
  const currencyIndex = keys.indexOf('currency');
  const captionFields = keys.map((k,i) => /^(availability|category|status|sku|model|model_or_sku)$/.test(k) ? i : -1).filter(i => i>=0);
  function caption(id) {
    const row = rows[id];
    const parts = [];
    if (row[priceIndex]) {
      const currency = row[currencyIndex] || /_(usd|eur|gbp|cad|aud|jpy|inr)$/.exec(keys[priceIndex])?.[1].toUpperCase();
      parts.push([row[priceIndex],currency].filter(Boolean).join(' '));
    }
    for (const i of captionFields) {
      if (row[i] && row[i] !== labelFor(id)) parts.push(row[i]);
      if (parts.length === 2) break;
    }
    return parts.join(' · ');
  }
  function mobileRow(tr,id,pos) {
    const row = rows[id], urls = photos(id);
    const cell = tr.insertCell();
    const summary = element('div',undefined,'mobile-record');
    if (urls.length) summary.append(thumbnail(urls[0],id,urls.length));
    const text = element('div');
    const first = row[titleIndex] || row[skuIndex] || row.find((value,i) => value && !pictures.get(id)?.has(i));
    const name = element('button',first || labelFor(id),'card-title');
    name.onclick = () => showRecord(pos);
    const info = caption(id) || row.find((value,i) => value && value !== first && !pictures.get(id)?.has(i));
    text.append(name);
    if (info) text.append(element('p',info));
    summary.append(text,icon('right'));
    cell.append(summary);
  }
  function rowNode(id, pos) {
    const tr = element('tr');
    if (compact.matches) {
      mobileRow(tr,id,pos);
    } else {
      tableCells(tr,id,pos);
    }
    tr.onclick = event => {
      if (!event.target.closest('a, button') && !window.getSelection()?.toString()) showRecord(pos);
    };
    return tr;
  }
  function tableCells(tr,id,pos) {
    for (const i of order) {
      if (!visible.has(i)) continue;
      const td = tr.insertCell();
      if (i === titleIndex) td.classList.add('primary');
      if (i === photoIndex) td.classList.add('picture');
      if (isNumber(i)) td.classList.add('number');
      fillCell(td,rows[id][i],i,id);
    }
    const end = tr.insertCell();
    end.className = 'row-end';
    end.append(action('right','View details for ' + labelFor(id),() => showRecord(pos)));
  }
  function card(id, pos) {
    const article = element('article');
    const urls = photos(id);
    const name = element('button',labelFor(id),'card-title');
    name.onclick = () => showRecord(pos);
    const data = caption(id);
    const description = element('div',undefined,'card-copy');
    description.append(name);
    if (data.length) description.append(element('p', data));
    article.append(thumbnail(urls[0],id,urls.length),description);
    return article;
  }

  function paint() {
    const start = page * pageSize, total = filtered.length;
    const fragment = document.createDocumentFragment();
    const gallery = view === 'gallery';
    columns.parentElement.hidden = compact.matches;
    for (let i=start; i<Math.min(start+pageSize,total); i++) {
      fragment.append(gallery ? card(filtered[i],i) : rowNode(filtered[i],i));
    }
    const area = byId(gallery ? 'gallery' : 'records');
    byId(gallery ? 'gallery' : 'body').replaceChildren(fragment);
    area.scrollTop = 0;
    const pages = Math.max(1,Math.ceil(total / pageSize));
    byId('previous').disabled = page === 0;
    byId('next').disabled = page+1 >= pages;
    byId('page').textContent = number(page+1) + ' / ' + number(pages);
    byId('range').textContent = total ? number(start+1)+'–'+number(Math.min(start+pageSize,total))+' of '+number(total) : '0 records';
    byId('empty').hidden = total > 0;
    byId('gallery').hidden = !gallery || !total;
    byId('records').hidden = gallery || !total;
    byId('reset').hidden = !search.value && !filter.value;
    const message = byId('empty').querySelector('p');
    if (!rows.length) message.textContent = 'This export contains no records.';
    else if (gallery && collection?.restricted && collection.found === collection.restricted) {
      message.textContent = 'All ' + collection.found + ' image URLs were restricted. See Overview for the reasons.';
    } else if (gallery && !pictures.size) message.textContent = 'This export contains no photos. Open Records to browse the data.';
    else message.textContent = gallery ? 'No photos match these filters.' : 'No records match these filters.';
  }
  function update() {
    const query = search.value.trim().toLowerCase();
    const scope = field.value;
    const mode = filter.value;
    const onlyPhotos = view === 'gallery' || mode === 'with';
    filtered = allRows.filter(id => {
      if (onlyPhotos && !pictures.has(id) || mode === 'missing' && pictures.has(id)) return false;
      if (mode === 'changed' && !changed.has(report.keys?.[id])) return false;
      if (mode === 'review' && !['stale','unverified'].includes(report.status?.[id])) return false;
      if (!query) return true;
      if (scope !== '') return rows[id][scope].toLowerCase().includes(query);
      return rows[id].some(value => value.toLowerCase().includes(query));
    });
    if (sorted >= 0) {
      const numericColumn = isNumber(sorted);
      filtered.sort((a,b) => {
        const left = rows[a][sorted], right = rows[b][sorted];
        if (!left || !right) return Number(!left)-Number(!right);
        const difference = numericColumn ? Number(left)-Number(right) : 0;
        return direction * (difference || collator.compare(left,right));
      });
    }
    const active = !!(mode || scope);
    byId('filters').classList.toggle('active',active);
    byId('filters').querySelector('.dot').hidden = !active;
    search.placeholder = scope ? 'Search ' + labels[scope] : 'Search all fields';
    search.setAttribute('aria-label',search.placeholder);
    sortIndicators();
    page = 0;
    paint();
  }
  if (!report.keys) {
    filter.querySelector('[value="changed"]').remove();
    filter.querySelector('[value="review"]').remove();
  }
  byId('reset').onclick = byId('clear-filters').onclick = () => {
    field.value = filter.value = search.value = '';
    closeMenus();
    update();
    search.focus();
  };
  filter.onchange = field.onchange = update;
  search.oninput = update;
  byId('size').onchange = event => {
    const first = page*pageSize;
    pageSize = Number(event.target.value);
    page = Math.floor(first/pageSize);
    paint();
  };
  byId('previous').onclick = () => { page--; paint(); };
  byId('next').onclick = () => { page++; paint(); };

  const pickers = [...document.querySelectorAll('.picker')];
  function closeMenus(focus = false) {
    for (const picker of pickers) {
      const button = picker.querySelector('button');
      const menu = picker.querySelector('.menu');
      if (focus && !menu.hidden) button.focus();
      menu.hidden = true;
      button.setAttribute('aria-expanded','false');
    }
  }
  for (const picker of pickers) {
    const button = picker.querySelector('button'), menu = picker.querySelector('.menu');
    button.onclick = () => {
      const opening = menu.hidden;
      closeMenus();
      if (!opening) return;
      button.setAttribute('aria-expanded','true');
      menu.hidden = false;
      const bounds = menu.getBoundingClientRect();
      menu.style.maxHeight = Math.max(120,innerHeight-bounds.top-16) + 'px';
    };
  }
  document.addEventListener('click',e => { if (!e.target.closest('.picker')) closeMenus(); });
  document.addEventListener('focusin',e => {
    if (!e.target.closest('.picker') || e.target.closest('.picker')?.querySelector('.menu').hidden) closeMenus();
  });

  // Record details always show the original cell text, even for a formatted
  // rating, a shortened link or an image array.
  async function copyValue(button, value, target) {
    try {
      await navigator.clipboard.writeText(value);
      button.replaceChildren(icon('check'));
      byId('copy-status').textContent = 'Copied to clipboard';
      setTimeout(() => {
        button.replaceChildren(icon('copy'));
        byId('copy-status').textContent = '';
      },1500);
    } catch {
      const range = document.createRange();
      range.selectNodeContents(target);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      byId('copy-status').textContent = 'Text selected. Use your device’s Copy command.';
    }
  }
  function showRecord(pos) {
    if (pos < 0 || pos >= filtered.length) return;
    current = pos;
    const id = filtered[pos], row = rows[id];
    byId('position').textContent = 'Record ' + number(pos+1) + ' of ' + number(filtered.length);
    byId('record-title').textContent = labelFor(id);
    byId('prior-record').disabled = !pos;
    byId('next-record').disabled = pos === filtered.length-1;
    byId('record-pictures').replaceChildren(...photos(id).map(url => thumbnail(url,id)));
    const values = byId('record-values');
    values.replaceChildren();
    row.forEach((value,i) => {
      const pair = element('div');
      const key = element('dt',headers[i] || labels[i]);
      const dd = element('dd');
      const url = webURL(value);
      const content = url ? link(url,value) : element('span',value || '—');
      dd.append(content);
      const evidence = report.evidence?.[id]?.[headers[i]];
      if (evidence) {
        const source = element('details');
        source.append(element('summary','Field source'),element('code',
          [evidence.source,evidence.selector,evidence.attr,evidence.observed_at].filter(Boolean).join(' · ')));
        dd.append(source);
      }
      pair.append(key,dd);
      if (value) {
        const copy = action('copy','Copy '+labels[i],() => copyValue(copy,value,content));
        dd.append(copy);
      }
      values.append(pair);
    });
    byId('record-scroll').scrollTop = 0;
    if (!detail.open) detail.showModal();
  }
  byId('dismiss').onclick = () => detail.close();
  byId('prior-record').onclick = () => showRecord(current-1);
  byId('next-record').onclick = () => showRecord(current+1);
  detail.onclose = () => byId('record-pictures').replaceChildren();

  let imagesInView = [], imagePos = 0;
  function showImage(id, url) {
    imagesInView = [];
    for (const rowId of detail.open ? [id] : filtered) {
      if (!pictures.has(rowId)) continue;
      for (const src of photos(rowId)) {
        if (rowId === id && src === url) imagePos = imagesInView.length;
        imagesInView.push({id:rowId,src});
      }
    }
    displayImage(imagePos);
    preview.showModal();
  }
  function displayImage(pos) {
    if (pos < 0 || pos >= imagesInView.length) return;
    imagePos = pos;
    const {id,src} = imagesInView[pos];
    const image = byId('full-image');
    byId('preview-title').textContent = image.alt = labelFor(id);
    byId('image-number').textContent = number(pos+1) + ' / ' + number(imagesInView.length);
    byId('prior-image').disabled = !pos;
    byId('next-image').disabled = pos === imagesInView.length-1;
    image.hidden = false;
    byId('image-error').hidden = true;
    image.onerror = () => { image.hidden = true; byId('image-error').hidden = false; };
    image.src = byId('original').href = src;
  }
  byId('prior-image').onclick = () => displayImage(imagePos-1);
  byId('next-image').onclick = () => displayImage(imagePos+1);
  byId('close').onclick = () => preview.close();
  preview.onclose = () => {
    imagesInView = [];
    byId('full-image').removeAttribute('src');
  };
  for (const dialog of [detail,preview]) {
    dialog.onclick = e => {
      if (e.target !== dialog) return;
      const rect = dialog.getBoundingClientRect();
      if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) dialog.close();
    };
  }
  document.addEventListener('keydown',e => {
    if (e.altKey || e.ctrlKey || e.metaKey || e.isComposing) return;
    if (preview.open || detail.open) {
      const step = e.key === 'ArrowLeft' ? -1 : e.key === 'ArrowRight' ? 1 : 0;
      if (step) {
        e.preventDefault();
        if (preview.open) displayImage(imagePos+step);
        else showRecord(current+step);
      }
      return;
    }
    if (e.key === 'Escape') closeMenus(true);
    if (e.key === '/' && !byId('tools').hidden && !e.target.matches('input,select')) {
      e.preventDefault();
      search.focus();
    }
  });

  function table(names, data, empty) {
    if (!data.length) { insights.append(element('p', empty, 'empty')); return; }
    const container = element('div', undefined, 'table-scroll');
    const grid = element('table'), head = grid.createTHead().insertRow(), body = grid.createTBody();
    names.forEach(name => head.append(element('th', name)));
    container.append(grid);
    insights.append(container);
    const more = element('button',undefined,'control more');
    let cursor = 0;
    function appendRows() {
      const end = Math.min(cursor+100,data.length);
      for (; cursor<end; cursor++) {
        const tr = body.insertRow();
        data[cursor].forEach(value => {
          const cell = tr.insertCell();
          const url = typeof value === 'string' && webURL(value);
          if (url) cell.append(link(url,value));
          else cell.textContent = value ?? '—';
        });
      }
      more.hidden = cursor === data.length;
      more.textContent = 'Show ' + Math.min(100,data.length-cursor) + ' more';
    }
    more.onclick = appendRows;
    appendRows();
    insights.append(more);
  }
  function overview() {
    const counters = element('dl');
    const count = pictures.size;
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
      const n = coverage[i];
      const pct = rows.length ? n * 100 / rows.length : 0;
      const line = element('div',undefined,'coverage');
      const bar = element('progress');
      bar.max = 100;
      bar.value = pct;
      bar.setAttribute('aria-label', name);
      line.append(element('span',labels[i]),bar,element('span',pct.toFixed(1)+'%'));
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
        return [c.action, row ? labelFor(index.get(c.key)) : c.key.slice(0,12), c.url, c.at];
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
  compact.addEventListener('change',() => {
    closeMenus();
    if (view === 'records') paint();
  });
  let lastDataView = 'records';
  const buttons = [...byId('views').querySelectorAll('button')];
  for (const button of buttons) button.onclick = () => {
    if (view === button.dataset.view) return;
    view = button.dataset.view;
    for (const tab of buttons) tab.setAttribute('aria-pressed',tab === button);
    const data = view === 'records' || view === 'gallery';
    if (view === 'gallery') byId('body').replaceChildren();
    if (view === 'records') byId('gallery').replaceChildren();
    byId('data').hidden = byId('tools').hidden = !data;
    byId('column-picker').hidden = view === 'gallery';
    byId('tools').classList.toggle('gallery-tools',view === 'gallery');
    byId('gallery').hidden = view !== 'gallery';
    byId('records').hidden = view !== 'records';
    insights.hidden = data;
    if (view === 'gallery' && filter.value === 'missing') filter.value = '';
    filter.querySelector('[value="missing"]').disabled = view === 'gallery';
    if (data) {
      insights.replaceChildren();
      if (view !== lastDataView) update();
      else paint();
      lastDataView = view;
    } else details();
  };
  for (const button of buttons) button.setAttribute('aria-pressed',button.dataset.view === view);
  byId('total').textContent = number(rows.length);
  byId('noun').textContent = rows.length === 1 ? 'record' : 'records';
  byId('photo-stat').hidden = !pictures.size && !collection?.found;
  byId('photo-count').textContent = number(pictures.size);
  refreshColumns();
})();
