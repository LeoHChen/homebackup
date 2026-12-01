'use strict';
// The page behind a share link. It only talks to /s/<id>/api/…, which
// serves this one album and nothing else.
(() => {
  const id = location.pathname.split('/')[2] || '';
  const base = '/s/' + encodeURIComponent(id) + '/api';
  const $ = sel => document.querySelector(sel);
  const h = (tag, attrs, ...kids) => {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k === 'class') el.className = v;
      else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else if (v === true) el.setAttribute(k, '');
      else el.setAttribute(k, v);
    }
    for (const c of kids.flat()) if (c != null && c !== false) el.append(c.nodeType ? c : document.createTextNode(String(c)));
    return el;
  };
  const main = $('#main');
  let album = null, at = 0;

  async function call(method, path, body) {
    let res;
    try {
      res = await fetch(base + path, { method, credentials: 'same-origin', headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined });
    } catch {
      throw { status: 0, message: "Can't reach the server. Check your connection and try again." };
    }
    if (res.status === 204) return null;
    let j = null;
    try { j = await res.json(); } catch {}
    if (!res.ok) throw { status: res.status, code: j && j.error && j.error.code, message: (j && j.error && j.error.message) || 'Something went wrong (' + res.status + ').' };
    return j;
  }

  function message(title, text) {
    main.replaceChildren(h('div', { class: 'share-msg' }, h('h2', null, title), h('p', null, text)));
  }

  function askPIN(note) {
    const input = h('input', { type: 'password', inputmode: 'numeric', autocomplete: 'off', placeholder: 'PIN', 'aria-label': 'PIN', required: true });
    const err = h('div', { class: 'error' + (note ? '' : ' hidden') }, note || '');
    const btn = h('button', { type: 'submit', class: 'primary' }, 'Open album');
    const form = h('form', { class: 'share-msg stack', onsubmit: async e => {
      e.preventDefault();
      btn.disabled = true;
      try { await call('POST', '/unlock', { pin: input.value }); await load(); }
      catch (ex) { err.textContent = ex.message; err.classList.remove('hidden'); input.select(); }
      finally { btn.disabled = false; }
    } }, h('h2', null, 'This album needs a PIN'), h('p', { class: 'hint' }, 'Ask the person who sent you the link.'), input, btn, err);
    main.replaceChildren(form);
    input.focus();
  }

  async function load() {
    try { album = await call('GET', '/info'); }
    catch (ex) {
      if (ex.code === 'pin_required') return askPIN();
      if (ex.status === 404) return message('Link not found', ex.message);
      if (ex.status === 410) return message('This link is closed', ex.message);
      if (ex.status === 403) return message('Not for this address', ex.message);
      return message('Could not open the album', ex.message);
    }
    document.title = album.title;
    $('#title').textContent = album.title;
    const n = album.items.length;
    const parts = [n + (n === 1 ? ' item' : ' items'), 'view only'];
    if (album.expiresAt) parts.push('available until ' + new Date(album.expiresAt).toLocaleDateString(undefined, { dateStyle: 'medium' }));
    if (album.viewer) parts.push('signed in as ' + album.viewer);
    $('#sub').textContent = parts.join(' · ');
    if (!n) return message('Nothing here anymore', 'The pictures in this album were removed.');
    main.replaceChildren(h('div', { class: 'grid' }, album.items.map((it, i) => {
      const img = h('img', { alt: it.caption || it.name, loading: 'lazy', src: base + '/items/' + it.id + '/thumbnail?size=small' });
      img.addEventListener('error', () => img.replaceWith(h('span', null, it.media === 'video' ? '🎬' : '🖼️')));
      return h('div', { class: 'tile', onclick: () => show(i) },
        h('div', { class: 'thumb' }, img, it.media === 'video' ? h('span', { class: 'play' }, '▶') : null));
    })));
  }

  function show(i) {
    at = (i + album.items.length) % album.items.length;
    const it = album.items[at];
    const src = base + '/items/' + it.id;
    const stage = $('#v-stage');
    stage.replaceChildren(it.media === 'video'
      ? h('video', { src: src + '/content', poster: src + '/thumbnail?size=large', controls: true, autoplay: true, playsinline: true })
      : h('img', { src: src + '/thumbnail?size=large', alt: it.caption || it.name }));
    $('#v-cap').replaceChildren(
      h('span', null, (at + 1) + ' of ' + album.items.length + (it.caption ? ' · ' + it.caption : '')),
      album.allowDownload ? h('a', { class: 'btn', href: src + '/content?download=1' }, 'Download original') : null);
    $('#viewer').classList.remove('hidden');
  }
  function hide() { $('#viewer').classList.add('hidden'); $('#v-stage').replaceChildren(); }
  $('#v-close').addEventListener('click', hide);
  $('#v-prev').addEventListener('click', () => show(at - 1));
  $('#v-next').addEventListener('click', () => show(at + 1));
  $('#viewer').addEventListener('click', e => { if (e.target.id === 'viewer' || e.target.id === 'v-stage') hide(); });
  document.addEventListener('keydown', e => {
    if ($('#viewer').classList.contains('hidden')) return;
    if (e.key === 'Escape') hide();
    else if (e.key === 'ArrowLeft') show(at - 1);
    else if (e.key === 'ArrowRight') show(at + 1);
  });
  let x0 = null;
  $('#viewer').addEventListener('touchstart', e => { x0 = e.touches[0].clientX; }, { passive: true });
  $('#viewer').addEventListener('touchend', e => {
    if (x0 == null) return;
    const dx = e.changedTouches[0].clientX - x0;
    x0 = null;
    if (Math.abs(dx) > 60) show(at + (dx < 0 ? 1 : -1));
  });
  load();
})();
