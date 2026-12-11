'use strict';
// HomeBackup dashboard. Talks to the same API as the apps (/api/v1) with a
// device token kept in this browser. No build step, no dependencies.

const API = '/api/v1';
const $ = (sel, root = document) => root.querySelector(sel);

// replaceChildren writes null as the text "null"; lists of children here
// often hold "nothing" for a part that does not apply, so leave those out.
{
  const replace = Element.prototype.replaceChildren;
  Element.prototype.replaceChildren = function (...kids) {
    return replace.apply(this, kids.flat(Infinity).filter(k => k != null && k !== false));
  };
}

// ---------- tiny DOM helper ----------
function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === 'class') el.className = v;
      else if (k === 'style') el.style.cssText = v;
      else if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
      else if (v === true) el.setAttribute(k, '');
      else el.setAttribute(k, v);
    }
  }
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c.nodeType ? c : document.createTextNode(String(c)));
  }
  return el;
}

// ---------- session ----------
const session = {
  get token() { try { return localStorage.getItem('hb.token'); } catch { return null; } },
  get deviceId() { try { return localStorage.getItem('hb.deviceId'); } catch { return null; } },
  set(token, deviceId) {
    try {
      localStorage.setItem('hb.token', token);
      if (deviceId) localStorage.setItem('hb.deviceId', deviceId); else localStorage.removeItem('hb.deviceId');
    } catch {}
  },
  clear() { try { localStorage.removeItem('hb.token'); localStorage.removeItem('hb.deviceId'); } catch {} },
};

class ApiError extends Error {
  constructor(status, code, message) { super(message); this.status = status; this.code = code; }
}

async function api(method, path, body, { raw = false, headers = {} } = {}) {
  const hdr = { ...headers };
  if (session.token) hdr.Authorization = 'Bearer ' + session.token;
  let payload = body;
  if (body !== undefined && body !== null && !(body instanceof ArrayBuffer) && !(body instanceof Blob) && !ArrayBuffer.isView(body)) {
    hdr['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(API + path, { method, headers: hdr, body: payload });
  } catch {
    setOffline(true);
    throw new ApiError(0, 'network', "Can't reach the server. Is it turned on and on this network?");
  }
  setOffline(false);
  if (res.status === 401 && path !== '/pair') {
    session.clear();
    showSignIn('This browser is no longer paired with the server. Pair it again to continue.');
    throw new ApiError(401, 'unauthorized', 'not paired');
  }
  if (!res.ok) {
    let msg = res.statusText, code = '';
    try { const j = await res.json(); if (j && j.error) { msg = j.error.message; code = j.error.code; } } catch {}
    throw new ApiError(res.status, code, msg);
  }
  if (raw) return res;
  if (res.status === 204) return null;
  const ct = res.headers.get('content-type') || '';
  return ct.includes('json') ? res.json() : res;
}

function friendly(e) {
  if (!(e instanceof ApiError)) return (e && e.message) || String(e);
  switch (e.status) {
    case 0: return e.message;
    case 400: return e.message || 'The server did not accept that request.';
    case 401: return 'That code is wrong or expired. Codes last 10 minutes; get a new one and try again.';
    case 403: return 'This backup is read-only. Only My Files can be changed.';
    case 404: return "The server doesn't have that anymore.";
    case 409: return e.message || 'Something with that name already exists.';
    case 413: return 'That file is too large for one upload.';
    case 422: return 'The upload was damaged in transit and was discarded. Try again.';
    case 429: return 'Too many attempts. Wait a few seconds and try again.';
    case 503: return 'The server is busy, most likely because its backup drive is busy with something else. Try again in a moment.';
    default: return e.message ? e.message : 'The server answered with error ' + e.status + '.';
  }
}

// ---------- formatting ----------
function fmtBytes(n) {
  n = Number(n) || 0;
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let i = 0;
  while (n >= 1000 && i < u.length - 1) { n /= 1000; i++; }
  return (i === 0 ? n : n.toFixed(n < 10 ? 2 : n < 100 ? 1 : 0)) + ' ' + u[i];
}
function fmtAgo(d) {
  if (!d) return '';
  const t = d instanceof Date ? d : new Date(d);
  const s = Math.round((Date.now() - t.getTime()) / 1000);
  if (isNaN(s)) return '';
  if (s < 45) return 'just now';
  if (s < 90) return 'a minute ago';
  const m = Math.round(s / 60);
  if (m < 60) return m + ' min ago';
  const hr = Math.round(m / 60);
  if (hr < 36) return hr + (hr === 1 ? ' hour ago' : ' hours ago');
  const days = Math.round(hr / 24);
  if (days < 14) return days + ' days ago';
  return t.toLocaleDateString();
}
function fmtDate(d) {
  if (!d) return '';
  const t = d instanceof Date ? d : new Date(d);
  return isNaN(t) ? '' : t.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
}
function shortKey(fp) {
  if (!fp) return '';
  const hex = fp.toUpperCase().slice(0, 16);
  return hex.match(/.{1,4}/g).join(' ');
}
function sourceName(s) {
  switch (s.type) {
    case 'drive': return 'My Files';
    case 'gdrive': return 'Google Drive backup';
    case 'gphotos-takeout': return 'Google Photos backup';
    case 'device-upload': return 'Device photos (' + s.id + ')';
    case 'icloud-local': return 'iCloud backup';
    default: return s.id;
  }
}
function sourceBlurb(s) {
  switch (s.type) {
    case 'drive': return 'Your own files. Edit them in Finder, the Files app, or here.';
    case 'gdrive': return 'A read-only copy of your Google Drive, refreshed on a schedule.';
    case 'gphotos-takeout': return 'Photos imported from Google Takeout archives placed in the inbox folder.';
    case 'device-upload': return 'Photos and videos backed up from your phone.';
    default: return '';
  }
}
function platformLabel(p) {
  return { ios: 'iPhone / iPad', macos: 'Mac', web: 'Web browser', cli: 'Command line' }[p] || p;
}
function platformIcon(p) {
  return { ios: '📱', macos: '💻', web: '🌐', cli: '⌨️' }[p] || '•';
}
function browserName() {
  const ua = navigator.userAgent;
  let b = 'Browser';
  if (/Edg\//.test(ua)) b = 'Edge';
  else if (/Chrome\//.test(ua)) b = 'Chrome';
  else if (/Firefox\//.test(ua)) b = 'Firefox';
  else if (/Safari\//.test(ua)) b = 'Safari';
  let os = '';
  if (/iPhone|iPad/.test(ua)) os = 'iPhone';
  else if (/Mac OS X/.test(ua)) os = 'Mac';
  else if (/Windows/.test(ua)) os = 'Windows';
  else if (/Android/.test(ua)) os = 'Android';
  else if (/Linux/.test(ua)) os = 'Linux';
  return os ? b + ' on ' + os : b;
}
function glyph(name) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('class', 'glyph');
  svg.setAttribute('aria-hidden', 'true');
  const use = document.createElementNS(ns, 'use');
  use.setAttribute('href', '/static/icons.svg#' + name);
  svg.append(use);
  return svg;
}
function fileIcon(f) {
  if (f.isDir) return glyph('files');
  if (f.media === 'photo') return glyph('photos');
  if (f.media === 'video') return glyph('video');
  const ext = (f.name.split('.').pop() || '').toLowerCase();
  if (['xls', 'xlsx', 'numbers', 'csv'].includes(ext)) return glyph('summary');
  if (['zip', 'tar', 'gz', 'dmg', '7z'].includes(ext)) return glyph('archive');
  if (['mp3', 'm4a', 'wav', 'flac', 'aac'].includes(ext)) return glyph('audio');
  return glyph('doc');
}

// ---------- UI plumbing ----------
let toastTimer;
function toast(msg, kind, action) {
  const t = $('#toast');
  t.replaceChildren(msg, action);
  t.className = 'toast' + (kind ? ' ' + kind : '');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.add('hidden'), action ? 10000 : kind === 'err' ? 6000 : 3500);
}
function setOffline(off) { $('#offline').classList.toggle('hidden', !off); }

// Modal helpers resolve their promise BEFORE closeModal(), because closing
// runs onClose, which resolves the same promise with the cancel value.
let modalCleanup = null;
function openModal(content, { wide = false, onClose } = {}) {
  closeModal();
  const card = $('#modal-card');
  card.className = 'modal-card' + (wide ? ' wide' : '');
  card.replaceChildren(content);
  $('#modal').classList.remove('hidden');
  modalCleanup = onClose || null;
}
function closeModal() {
  $('#modal').classList.add('hidden');
  $('#modal-card').replaceChildren();
  if (modalCleanup) { try { modalCleanup(); } catch {} }
  modalCleanup = null;
}
$('#modal').addEventListener('click', e => { if (e.target === $('#modal')) closeModal(); });
document.addEventListener('keydown', e => { if (e.key === 'Escape') closeModal(); });

function confirmBox(title, text, okLabel = 'OK', danger = false) {
  return new Promise(resolve => {
    openModal(h('div', null,
      h('h2', null, title),
      h('p', null, text),
      h('div', { class: 'modal-actions' },
        h('button', { onclick: () => { resolve(false); closeModal(); } }, 'Cancel'),
        h('button', { class: danger ? 'danger' : 'primary', onclick: () => { resolve(true); closeModal(); } }, okLabel))),
      { onClose: () => resolve(false) });
  });
}
function promptBox(title, label, value = '', okLabel = 'OK') {
  return new Promise(resolve => {
    const input = h('input', { value, autofocus: true });
    const form = h('form', { class: 'stack', onsubmit: e => { e.preventDefault(); resolve(input.value.trim()); closeModal(); } },
      h('h2', null, title),
      h('label', null, label),
      input,
      h('div', { class: 'modal-actions' },
        h('button', { type: 'button', onclick: () => { resolve(null); closeModal(); } }, 'Cancel'),
        h('button', { type: 'submit', class: 'primary' }, okLabel)));
    openModal(form, { onClose: () => resolve(null) });
    setTimeout(() => { input.focus(); input.select(); }, 0);
  });
}

// ---------- sign in ----------
// A page left open across an update of the server keeps running the script
// it was loaded with. It says so once it notices.
const pageVersion = (document.querySelector('meta[name="hb-version"]') || {}).content || '';
function checkVersion(v) {
  if (!v || !pageVersion || v === pageVersion || $('#stale')) return;
  document.body.prepend(h('div', { id: 'stale', class: 'banner' }, 'The server was updated to ' + v + '. ',
    h('a', { href: '#', onclick: e => { e.preventDefault(); location.reload(); } }, 'Reload this page'), ' to get the new version.'));
}
let health = null;
async function loadHealth() {
  try {
    const res = await fetch(API + '/health');
    health = await res.json();
    setOffline(false);
    checkVersion(health.version);
  } catch {
    health = null;
    setOffline(true);
  }
  return health;
}

async function showSignIn(message) {
  $('#shell').classList.add('hidden');
  $('#signin').classList.remove('hidden');
  const msg = $('#signin-msg');
  msg.textContent = message || '';
  msg.classList.toggle('hidden', !message);
  $('#signin-host').textContent = location.hostname;
  await loadHealth();
  $('#signin-key').textContent = health
    ? (health.certFingerprint ? shortKey(health.certFingerprint) : 'none (plain HTTP, not encrypted)')
    : 'server unreachable';
}

$('#pair-form').addEventListener('submit', async e => {
  e.preventDefault();
  const err = $('#pair-error');
  err.classList.add('hidden');
  const code = $('#pair-code').value.replace(/\D/g, '');
  if (code.length !== 6) { err.textContent = 'Enter the 6-digit code.'; err.classList.remove('hidden'); return; }
  const btn = e.target.querySelector('button[type=submit]');
  btn.disabled = true;
  try {
    const r = await api('POST', '/pair', { code, deviceName: browserName(), platform: 'web' });
    if (health && health.certFingerprint && r.certFingerprint && r.certFingerprint !== health.certFingerprint) {
      throw new Error("The server's key changed while pairing. Do not use this server.");
    }
    session.set(r.token, r.deviceId);
    $('#pair-code').value = '';
    await start();
  } catch (ex) {
    err.textContent = friendly(ex);
    err.classList.remove('hidden');
  } finally {
    btn.disabled = false;
  }
});

$('#token-form').addEventListener('submit', async e => {
  e.preventDefault();
  const tok = $('#admin-token').value.trim();
  if (!tok) return;
  session.set(tok, null);
  try {
    await api('GET', '/status');
    $('#admin-token').value = '';
    await start();
  } catch (ex) {
    session.clear();
    const err = $('#pair-error');
    err.textContent = ex.status === 401 ? 'That token was not accepted.' : friendly(ex);
    err.classList.remove('hidden');
  }
});

// ---------- shell + router ----------
let status = null; // last /status
let statusRequest = null;
function dashboardStatus() {
  if (!statusRequest) statusRequest = api('GET', '/status')
    .then(st => (status = st)).finally(() => { statusRequest = null; });
  return statusRequest;
}
const routes = { overview: renderOverview, files: renderFiles, photos: renderPhotos, albums: renderAlbums, explore: renderExplore, map: renderMap, place: renderPlace, people: renderPeople, person: renderPerson, summary: renderSummary, search: renderSearch, 'model-usage': renderModelUsage, shared: renderShared, devices: renderDevices, activity: renderActivity, settings: renderSettings };
let liveTimer = null;
function stopLive() { if (liveTimer) { clearInterval(liveTimer); liveTimer = null; } }
// What a page set up outside its own elements (observers, window listeners)
// is undone when another page is shown.
let leaving = [];
function onLeave(fn) { leaving.push(fn); }
function leavePage() { for (const fn of leaving.splice(0)) { try { fn(); } catch {} } }

// A browser cannot send the device token with the requests an <img> or
// <video> makes. The server gives a signed-in dashboard a cookie that stands
// for the token on thumbnails and file contents. Without it (an older
// server, cookies blocked) pictures are fetched one by one instead.
let mediaCookie = false;
let mediaTimer = null;
async function mediaSession() {
  try { await api('POST', '/session'); mediaCookie = true; } catch { mediaCookie = false; }
}
function thumbURL(id, size) { return API + '/files/' + encodeURIComponent(id) + '/thumbnail?size=' + size; }

async function start() {
  $('#signin').classList.add('hidden');
  $('#shell').classList.remove('hidden');
  loadHealth();
  const metadata = dashboardStatus().catch(() => null);
  await mediaSession();
  if (!session.token) return;
  if (!mediaTimer) mediaTimer = setInterval(() => { if (session.token) mediaSession(); }, 6 * 3600 * 1000);
  route();
  const currentStatus = await metadata;
  if (!session.token) return;
  $('#nav-host').textContent = (currentStatus && currentStatus.hostname) || location.hostname;
  $('#nav-version').textContent = currentStatus ? 'homebackupd ' + currentStatus.version : '';
}

function setMenu(open) {
  $('.sidebar').classList.toggle('open', open);
  $('#menu-toggle').setAttribute('aria-expanded', String(open));
}
$('#menu-toggle').addEventListener('click', () => setMenu(!$('.sidebar').classList.contains('open')));
$('#nav-body').addEventListener('click', e => {
  if (e.target.closest('[data-nav]')) setMenu(false);
});
document.addEventListener('keydown', e => {
  if (e.key === 'Escape' && $('.sidebar').classList.contains('open')) {
    setMenu(false);
    $('#menu-toggle').focus();
  }
});

function route(restore) {
  if (!session.token) return;
  const hash = location.hash.replace(/^#\/?/, '') || 'overview';
  const [name, qs] = hash.split('?');
  const params = new URLSearchParams(qs || '');
  const fn = routes[name] || renderOverview;
  setMenu(false);
  const current = name === 'model-usage' ? 'search' : name === 'person' ? 'people' : name === 'place' ? 'explore' : routes[name] ? name : 'overview';
  document.querySelectorAll('[data-nav]').forEach(a => {
    const active = a.dataset.nav === current;
    a.classList.toggle('active', active);
    if (active) a.setAttribute('aria-current', 'page');
    else a.removeAttribute('aria-current');
  });
  stopLive();
  leavePage();
  closeModal();
  closeViewer(true);
  if (health) loadHealth(); // notices an update of the server
  $('#main').classList.toggle('wide', name === 'photos');
  $('#main').classList.toggle('full', name === 'map');
  $('#search-input').value = name === 'search' ? (params.get('q') || '') : '';
  const main = $('#main');
  main.replaceChildren(h('p', { class: 'muted' }, 'Loading…'));
  fn(params, main, restore).catch(e => {
    if (e.status === 401) return;
    main.replaceChildren(pageHead(name[0].toUpperCase() + name.slice(1)), h('div', { class: 'error' }, friendly(e)));
  });
}
window.addEventListener('hashchange', route);
$('#search-form').addEventListener('submit', e => {
  e.preventDefault();
  setMenu(false);
  const q = $('#search-input').value.trim();
  nav('search', q ? { q } : null);
});

function pageHead(title, ...actions) {
  return h('div', { class: 'page-head' }, h('h1', null, title), h('div', { class: 'row' }, actions));
}
function pageEmpty(icon, ...content) {
  return h('div', { class: 'empty page-empty' },
    h('span', { class: 'empty-icon' }, glyph(icon)), h('div', null, content));
}
function nav(name, params) {
  const qs = params ? '?' + new URLSearchParams(params).toString() : '';
  location.hash = '#/' + name + qs;
}

// ---------- overview ----------
async function renderOverview(params, main) {
  const draw = async () => {
    const [st, devices] = await Promise.all([dashboardStatus(), api('GET', '/devices').catch(() => null)]);
    status = st;
    $('#nav-host').textContent = st.hostname || location.hostname;
    $('#nav-version').textContent = 'homebackupd ' + st.version;
    const disk = st.disk;
    const frac = disk && disk.total ? disk.used / disk.total : 0;
    const files = st.sources.reduce((a, s) => a + (s.files || 0), 0);
    const bytes = st.sources.reduce((a, s) => a + (s.bytes || 0), 0);
    const problems = st.sources.filter(s => s.lastError);

    const storage = h('section', { class: 'storage-card' },
      h('div', { class: 'storage-copy' }, h('h2', null, glyph('drive'), 'Backup drive'),
        disk && disk.total ? [
          h('div', { class: 'storage-number' }, fmtBytes(disk.free), h('small', null, ' free')),
          h('div', { class: 'bar' + (frac > 0.9 ? ' full' : ''), 'aria-hidden': 'true' },
            h('div', { style: 'width:' + Math.min(100, frac * 100).toFixed(1) + '%' })),
          h('div', { class: 'hint' }, Math.round(frac * 100) + '% used · ' + fmtBytes(disk.used) + ' of ' + fmtBytes(disk.total)),
          frac > 0.9 ? h('p', { class: 'error', style: 'margin-top:8px' }, 'The backup drive is almost full. Free up space or move the root to a bigger drive.') : null,
        ] : h('p', { class: 'hint' }, 'Drive capacity is unavailable.')),
      h('img', { class: 'storage-art', src: '/static/drive.svg', alt: '' }));
    const metric = (icon, label, value, href) => h('a', { class: 'card metric', href },
      h('span', { class: 'metric-icon' }, glyph(icon)), h('span', { class: 'metric-label' }, label), h('strong', null, value));
    const metrics = h('div', { class: 'overview-stats' },
      metric('files', 'Files backed up', files.toLocaleString(), '#/files'),
      metric('archive', 'Backup size', fmtBytes(bytes), '#/files'),
      metric('devices', 'Paired devices', devices == null ? '—' : devices.length.toLocaleString(), '#/devices'));

    const server = h('div', { class: 'card' },
      h('h2', null, 'Server details'),
      h('dl', { class: 'kv' },
        h('dt', null, 'Name'), h('dd', null, st.hostname || location.hostname),
        h('dt', null, 'Address'), h('dd', { class: 'mono' }, location.origin),
        h('dt', null, 'Server key'), h('dd', { class: 'mono' }, health && health.certFingerprint ? shortKey(health.certFingerprint) : 'none (plain HTTP)'),
        h('dt', null, 'Version'), h('dd', null, st.version),
        h('dt', null, 'Running since'), h('dd', null, fmtDate(st.started) + ' (' + fmtAgo(st.started).replace(' ago', '') + ')'),
        h('dt', null, 'Devices'), h('dd', null, h('a', { href: '#/devices' }, devices == null ? 'Unavailable' : devices.length + ' paired'))));

    const sources = h('div', { class: 'card wide' },
      h('div', { class: 'row between' }, h('h2', null, 'Backup sources'), h('a', { href: '#/files', class: 'small' }, 'Browse files →')),
      st.sources.length === 0 ? h('div', { class: 'empty' }, 'No sources configured. Add them to homebackup.json on the server.') :
      h('table', null,
        h('thead', null, h('tr', null, h('th', null, 'Source'), h('th', { class: 'num' }, 'Files'), h('th', { class: 'num' }, 'Size'), h('th', null, 'Last sync'), h('th', null, 'Status'), h('th', null))),
        h('tbody', null, st.sources.map(s => h('tr', null,
          h('td', null, h('div', null, h('b', null, sourceName(s))), h('div', { class: 'hint' }, sourceBlurb(s))),
          h('td', { class: 'num' }, (s.files || 0).toLocaleString()),
          h('td', { class: 'num' }, fmtBytes(s.bytes || 0)),
          h('td', null, s.lastSync ? h('span', { title: fmtDate(s.lastSync) }, fmtAgo(s.lastSync)) : h('span', { class: 'muted' }, s.type === 'drive' || s.type === 'device-upload' ? '—' : 'never')),
          h('td', null, sourceBadge(s)),
          h('td', { class: 'actions' }, (s.type === 'gdrive' || s.type === 'gphotos-takeout') ? h('button', { class: 'small', disabled: s.running, onclick: async () => {
            try { await api('POST', '/sources/' + encodeURIComponent(s.id) + '/sync'); toast('Sync started for ' + sourceName(s)); setTimeout(draw, 1500); }
            catch (e) { toast(friendly(e), 'err'); }
          } }, 'Sync now') : null))))));

    const next = devices != null ? nextSteps(st, devices) : null;
    // While its drive is busy the server answers with the numbers it last read.
    const old = st.asOf && Date.now() - new Date(st.asOf).getTime() > 90 * 1000;
    main.replaceChildren(
      pageHead('Overview', h('button', { class: 'small', onclick: draw }, glyph('refresh'), ' Refresh')),
      old ? h('p', { class: 'notice', style: 'margin-bottom:14px' },
        'The server is slow to answer right now, most likely because its backup drive is busy with something else. These numbers are from ' + fmtAgo(st.asOf) + '.') : null,
      problems.length ? h('div', { class: 'error', style: 'margin-bottom:14px' },
        h('b', null, problems.length === 1 ? 'One backup has a problem. ' : problems.length + ' backups have problems. '),
        problems.map(s => h('div', null, sourceName(s) + ': ' + s.lastError))) : null,
      storage, metrics, h('div', { class: 'cards overview-details' }, sources, server, next));
  };
  await draw();
  liveTimer = setInterval(() => draw().catch(() => {}), 20000);
}

function sourceBadge(s) {
  if (s.running) return h('span', { class: 'badge busy' }, 'Syncing…');
  if (s.lastError) return h('span', { class: 'badge err', title: s.lastError }, 'Error');
  if (s.type === 'drive') return h('span', { class: 'badge ok' }, 'Ready');
  if (s.type === 'device-upload') return h('span', { class: 'badge ok' }, s.files ? 'Receiving' : 'Waiting for photos');
  if (!s.lastSync) return h('span', { class: 'badge' }, 'Not synced yet');
  return h('span', { class: 'badge ok' }, 'Up to date');
}

function nextSteps(st, devices) {
  const items = [];
  const real = devices.filter(d => d.platform !== 'web');
  items.push(step(true, 'Server is running', 'Version ' + st.version + ' on ' + (st.hostname || location.hostname) + '.'));
  items.push(step(real.length > 0, real.length ? real.length + (real.length === 1 ? ' device paired' : ' devices paired') : 'Pair your Mac and iPhone',
    real.length ? 'Add more under Devices.' : 'Devices → Add a device shows a code to enter in the HomeBackup app.', real.length ? null : () => nav('devices')));
  for (const s of st.sources) {
    if (s.type === 'gphotos-takeout' && !s.files) {
      items.push(step(false, 'Import your Google Photos', 'Download your photos from takeout.google.com and drop the zip files into ' + ((s.options && s.options.inbox) || 'the inbox folder') + ' on the server. They are imported on the next sync.'));
    }
    if (s.type === 'gdrive' && !s.lastSync) {
      items.push(step(false, 'Sign in to Google Drive', 'Run homebackupd -config <file> auth ' + s.id + ' on the server once.'));
    }
    if (s.type === 'drive' && !s.files) {
      items.push(step(false, 'Put something in My Files', 'Open My Files in Finder or the Files app and drop a file in. It shows up here and is kept with history.', () => nav('files', { source: s.id })));
    }
    if (s.type === 'device-upload' && !s.files) {
      items.push(step(false, 'Turn on photo backup on your iPhone', 'In the HomeBackup app, Settings → Back up this device\'s photos.'));
    }
  }
  if (items.every(i => i.done)) items.push(step(true, 'All set', 'Everything is paired and syncing.'));
  return h('div', { class: 'card' }, h('h2', null, 'Getting started'),
    h('ul', { class: 'checklist' }, items.map(i => h('li', null,
      h('span', { class: 'mark ' + (i.done ? 'ok' : 'muted') }, i.done ? '✓' : '○'),
      h('div', { class: 'grow' }, h('div', null, h('b', null, i.title)), h('div', { class: 'hint' }, i.text)),
      i.action ? h('button', { class: 'small', onclick: i.action }, 'Open') : null))));
}
function step(done, title, text, action) { return { done, title, text, action }; }

// Whether photo folders are shown grouped (the default) or file by file.
const groupPref = {
  get() { try { return localStorage.getItem('hb.group') !== '0'; } catch { return true; } },
  set(on) { try { localStorage.setItem('hb.group', on ? '1' : '0'); } catch {} },
};

// ---------- files ----------
const fileNameOrder = new Intl.Collator(undefined, { numeric: true });
async function sourcesList() {
  if (!status) await dashboardStatus();
  return status.sources;
}

async function renderFiles(params, main) {
  const sources = await sourcesList();
  if (!sources.length) { main.replaceChildren(pageHead('Files'), pageEmpty('files', 'No sources configured.')); return; }
  const srcId = params.get('source') || (sources.find(s => s.type === 'drive') || sources[0]).id;
  const src = sources.find(s => s.id === srcId) || sources[0];
  const path = params.get('path') || '';
  const trash = params.get('trash') === '1';
  const writable = src.type === 'drive';

  const tabs = h('div', { class: 'tabs' }, sources.map(s => h('button', { class: s.id === src.id ? 'active' : '', onclick: () => nav('files', { source: s.id }) }, sourceName(s))));
  const crumbs = h('div', { class: 'crumbs' });
  const parts = path ? path.split('/') : [];
  crumbs.append(h('a', { href: '#', onclick: e => { e.preventDefault(); nav('files', { source: src.id }); } }, sourceName(src)));
  parts.forEach((p, i) => {
    crumbs.append(h('span', { class: 'sep' }, '›'));
    const sub = parts.slice(0, i + 1).join('/');
    crumbs.append(i === parts.length - 1 ? h('b', null, p) : h('a', { href: '#', onclick: e => { e.preventDefault(); nav('files', { source: src.id, path: sub }); } }, p));
  });

  const body = h('div', { class: 'table-scroll' });
  const fileInput = h('input', { type: 'file', multiple: true, style: 'display:none', onchange: () => uploadFiles(src, path, [...fileInput.files], body).then(load) });
  const toolbar = h('div', { class: 'toolbar' },
    trash ? h('button', { class: 'small', onclick: () => nav('files', { source: src.id }) }, '← Back to files') :
      h('button', { class: 'small', onclick: () => nav('files', { source: src.id, trash: '1' }) }, 'Trash' + (src.trashedFiles ? ' (' + src.trashedFiles + ')' : '')),
    writable && !trash ? [
      h('button', { class: 'small', onclick: async () => {
        const name = await promptBox('New folder', 'Folder name', '', 'Create');
        if (!name) return;
        try { await api('POST', '/folders', { source: src.id, path: path ? path + '/' + name : name }); toast('Folder created'); load(); }
        catch (e) { toast(friendly(e), 'err'); }
      } }, 'New folder'),
      h('button', { class: 'small', onclick: () => fileInput.click() }, 'Upload…'),
      fileInput,
    ] : null,
    h('span', { class: 'grow' }),
    h('span', { class: 'hint' }, writable ? 'Changes here show up in Finder and the Files app.' : 'Read-only copy. Change the original in ' + (src.type === 'gdrive' ? 'Google Drive' : src.type === 'gphotos-takeout' ? 'Google Photos' : 'the app') + '.'));

  main.replaceChildren(pageHead('Files'), tabs, crumbs, toolbar, body);

  async function load() {
    body.replaceChildren(h('p', { class: 'muted' }, 'Loading…'));
    if (trash) return loadTrash();
    const r = await api('GET', '/files?source=' + encodeURIComponent(src.id) + '&path=' + encodeURIComponent(path));
    const items = (r.items || []).sort((a, b) => (Number(!!b.isDir) - Number(!!a.isDir)) || fileNameOrder.compare(a.name, b.name));
    if (!items.length) {
      body.replaceChildren(h('div', { class: 'empty' }, writable ? 'This folder is empty. Drop files here from Finder, or use Upload.' : 'Nothing here yet.'));
      return;
    }
    const media = items.filter(f => f.media).length;
    if (media > 0 && media >= items.filter(f => !f.isDir).length * 0.5) {
      const group = groupPref.get();
      const toggle = h('input', { type: 'checkbox', checked: group, onchange: () => { groupPref.set(toggle.checked); load(); } });
      const view = gridView(src, items, writable, load, group);
      const holder = h('div');
      const sel = selectionFor(view, holder, () => (path.split('/').pop() || sourceName(src)));
      body.replaceChildren(
        h('div', { class: 'row', style: 'margin-bottom:10px' },
          h('button', { class: 'small', onclick: sel.toggle }, 'Select'),
          h('label', { class: 'row hint' }, toggle, 'Group similar photos, and fold Live Photo videos and edit files into their photo')),
        holder, view);
    } else {
      body.replaceChildren(listView(src, items, writable, load));
    }
  }
  async function loadTrash() {
    const items = await api('GET', '/trash?source=' + encodeURIComponent(src.id));
    const keep = status && status.retention ? status.retention.trashDays : null;
    const note = h('p', { class: 'hint' }, keep ? 'Deleted files are kept for ' + keep + ' days, then removed for good.' : '');
    if (!items.length) { body.replaceChildren(note, h('div', { class: 'empty' }, 'The trash is empty.')); return; }
    body.replaceChildren(note, h('table', null,
      h('thead', null, h('tr', null, h('th', null, 'Name'), h('th', null, 'Was in'), h('th', { class: 'num' }, 'Size'), h('th', null, 'Deleted'), h('th', null))),
      h('tbody', null, items.map(f => h('tr', null,
        h('td', null, h('div', { class: 'name-cell' }, h('span', { class: 'icon' }, fileIcon(f)), h('span', { class: 'name' }, f.name))),
        h('td', { class: 'muted' }, f.path.includes('/') ? f.path.slice(0, f.path.lastIndexOf('/')) : '(top level)'),
        h('td', { class: 'num' }, f.isDir ? '' : fmtBytes(f.size)),
        h('td', { title: fmtDate(f.deletedAt) }, fmtAgo(f.deletedAt)),
        h('td', { class: 'actions' }, h('button', { class: 'small', onclick: async () => {
          try { await api('POST', '/files/' + encodeURIComponent(f.id) + '/restore', {}); toast('Restored ' + f.name); load(); }
          catch (e) {
            if (e.status === 409) {
              const p = await promptBox('Restore to a new name', 'A file already exists at the original place. Restore as:', f.path, 'Restore');
              if (p) { try { await api('POST', '/files/' + encodeURIComponent(f.id) + '/restore', { path: p }); toast('Restored'); load(); } catch (e2) { toast(friendly(e2), 'err'); } }
            } else toast(friendly(e), 'err');
          }
        } }, 'Restore')))))));
  }
  await load();
}

// Keep large folders navigable without creating every row and thumbnail at
// once. The whole sorted file list still backs previews and stack membership.
function appendFolderPages(container, nodes, host) {
  let next = nodes.next();
  const more = h('button', { class: 'small', onclick: append }, 'Show more');
  function append() {
    const batch = document.createDocumentFragment();
    for (let n = 0; !next.done && n < 200; n++) {
      batch.append(next.value);
      next = nodes.next();
    }
    container.append(batch);
    if (next.done) more.remove();
  }
  host.append(more);
  append();
}

function listView(src, items, writable, reload) {
  const body = h('tbody');
  const wrap = h('div', null, h('table', null,
    h('thead', null, h('tr', null, h('th', null, 'Name'), h('th', { class: 'num' }, 'Size'), h('th', null, 'Modified'), h('th', null))), body));
  function* rows() {
    for (const f of items) {
      const open = () => f.isDir ? nav('files', { source: src.id, path: f.path }) : preview(f);
      yield h('tr', { class: 'clickable' },
        h('td', { onclick: open }, h('div', { class: 'name-cell' }, h('span', { class: 'icon' }, fileIcon(f)), h('span', { class: 'name' }, f.name))),
        h('td', { class: 'num', onclick: open }, f.isDir ? '' : fmtBytes(f.size)),
        h('td', { onclick: open, title: fmtDate(f.modified) }, f.isDir ? '' : fmtAgo(f.modified)),
        h('td', { class: 'actions' }, fileActions(src, f, writable, reload)));
    }
  }
  appendFolderPages(body, rows(), wrap);
  return wrap;
}

function gridView(src, items, writable, reload, group = true) {
  const folders = items.filter(f => f.isDir);
  let files = items.filter(f => !f.isDir);
  files.forEach(f => { delete f.companions; });
  if (group) files = foldCompanions(files);
  else files = files.map(f => ({ ...f, stack: null }));
  const wrap = h('div');
  if (folders.length) wrap.append(h('div', { class: 'chips' }, folders.map(f => h('button', { class: 'small', onclick: () => nav('files', { source: src.id, path: f.path }) }, '📁 ' + f.name))));
  const grid = h('div', { class: 'grid' });
  wrap.append(grid);
  appendFolderPages(grid, stackedTiles(files, f => {
    const img = f.media ? h('img', { alt: f.name, loading: 'lazy' }) : null;
    const tile = h('div', { class: 'tile', onclick: () => preview(f, { src, writable, reload, siblings: files }) },
      h('div', { class: 'thumb' }, img || fileIcon(f)),
      h('div', { class: 'cap', title: f.name }, f.name));
    if (img) lazyThumb(img, f.id, 'small');
    tile._file = f;
    return tile;
  }), wrap);
  return wrap;
}

const thumbObserver = new IntersectionObserver(entries => {
  for (const e of entries) {
    if (!e.isIntersecting) continue;
    thumbObserver.unobserve(e.target);
    const { id, size } = e.target.dataset;
    loadThumb(e.target, id, size);
  }
}, { rootMargin: '300px' });
function lazyThumb(img, id, size) { img.dataset.id = id; img.dataset.size = size; thumbObserver.observe(img); }
async function loadThumb(img, id, size) {
  if (mediaCookie) {
    img.addEventListener('error', () => img.replaceWith(h('span', null, '🖼️')), { once: true });
    img.src = thumbURL(id, size);
    return;
  }
  try {
    const res = await api('GET', '/files/' + encodeURIComponent(id) + '/thumbnail?size=' + size, undefined, { raw: true });
    const blob = await res.blob();
    img.src = URL.createObjectURL(blob);
  } catch {
    img.replaceWith(h('span', null, '🖼️'));
  }
}

function fileActions(src, f, writable, reload) {
  const acts = [];
  if (!f.isDir) {
    acts.push(h('button', { class: 'small', onclick: e => { e.stopPropagation(); download(f); } }, 'Download'));
    acts.push(h('button', { class: 'small', onclick: e => { e.stopPropagation(); showVersions(f, reload); } }, 'Versions'));
  }
  if (writable && f.id) {
    acts.push(h('button', { class: 'small', onclick: async e => {
      e.stopPropagation();
      const name = await promptBox('Rename', 'New name', f.name, 'Rename');
      if (!name || name === f.name) return;
      const dir = f.path.includes('/') ? f.path.slice(0, f.path.lastIndexOf('/') + 1) : '';
      try { await api('PATCH', '/files/' + encodeURIComponent(f.id), { path: dir + name }); toast('Renamed'); reload(); }
      catch (ex) { toast(friendly(ex), 'err'); }
    } }, 'Rename'));
    acts.push(h('button', { class: 'small danger', onclick: async e => {
      e.stopPropagation();
      if (!await confirmBox('Move to trash?', (f.isDir ? 'The folder ' : 'The file ') + f.name + ' moves to the trash, where it is kept for a while and can be restored.', 'Move to trash', true)) return;
      try { await api('DELETE', '/files/' + encodeURIComponent(f.id)); toast('Moved to trash'); reload(); }
      catch (ex) { toast(friendly(ex), 'err'); }
    } }, 'Delete'));
  }
  return acts;
}

async function download(f, version) {
  toast('Downloading ' + f.name + '…');
  try {
    const q = version ? '?version=' + encodeURIComponent(version) : '';
    const res = await api('GET', '/files/' + encodeURIComponent(f.id) + '/content' + q, undefined, { raw: true });
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    const a = h('a', { href: url, download: f.name });
    document.body.append(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
  } catch (e) { toast(friendly(e), 'err'); }
}

function preview(f, ctx = {}) {
  if (f.media) {
    const list = (ctx.siblings || []).filter(x => x.media && !x.isDir);
    const i = list.findIndex(x => x.id === f.id);
    openViewer(i >= 0 ? listSeq(list, i) : listSeq([f], 0), { searchQuery: ctx.searchQuery });
    return;
  }
  const info = h('dl', { class: 'kv' },
    h('dt', null, 'Size'), h('dd', null, fmtBytes(f.size)),
    h('dt', null, 'Modified'), h('dd', null, fmtDate(f.modified)),
    h('dt', null, 'Path'), h('dd', { class: 'mono small' }, f.path),
    f.sha256 ? [h('dt', null, 'SHA-256'), h('dd', { class: 'mono small' }, f.sha256.slice(0, 16) + '…')] : null);
  const box = h('div', { class: 'lightbox' });
  if (f.media) {
    const img = h('img', { alt: f.name });
    box.append(img);
    loadThumb(img, f.id, 'large');
  } else {
    box.append(h('div', { class: 'empty', style: 'font-size:48px' }, fileIcon(f)));
  }
  const labels = h('div', { class: 'labels' });
  if (f.media) showLabels(labels, f, ctx.labels);
  const companions = (f.companions || []).length ? h('p', { class: 'hint', style: 'margin-top:10px' }, 'Belongs to this photo: ',
    f.companions.map(c => h('button', { class: 'small', style: 'margin-right:6px', onclick: () => download(c) }, (c.media === 'video' ? 'Live Photo video' : 'Edit file') + ' · ' + c.name))) : null;
  openModal(h('div', null,
    h('h2', { style: 'overflow-wrap:anywhere' }, f.name),
    box,
    labels,
    companions,
    h('div', { style: 'margin-top:12px' }, info),
    h('div', { class: 'modal-actions' },
      h('button', { onclick: () => showVersions(f, ctx.reload) }, 'Versions'),
      h('button', { class: 'primary', onclick: () => download(f) }, 'Download'),
      h('button', { onclick: closeModal }, 'Close'))), { wide: !!f.media });
}

async function showVersions(f, reload) {
  let versions;
  try { versions = await api('GET', '/files/' + encodeURIComponent(f.id) + '/versions'); }
  catch (e) { toast(friendly(e), 'err'); return; }
  const keep = status && status.retention;
  openModal(h('div', null,
    h('h2', null, 'Versions of ' + f.name),
    h('p', { class: 'hint' }, keep ? 'Previous versions are kept for ' + keep.versionDays + ' days (at most ' + keep.maxVersions + ' per file). The current version is always kept.' : ''),
    h('table', null,
      h('thead', null, h('tr', null, h('th', null, 'Saved'), h('th', { class: 'num' }, 'Size'), h('th', null))),
      h('tbody', null,
        h('tr', null, h('td', null, h('b', null, 'Current'), h('span', { class: 'muted' }, ' · ' + fmtDate(f.modified))), h('td', { class: 'num' }, fmtBytes(f.size)), h('td', { class: 'actions' }, h('button', { class: 'small', onclick: () => download(f) }, 'Download'))),
        versions.length ? versions.map(v => h('tr', null,
          h('td', { title: fmtDate(v.created) }, fmtAgo(v.created), h('span', { class: 'muted small' }, ' · edited ' + fmtDate(v.modified))),
          h('td', { class: 'num' }, fmtBytes(v.size)),
          h('td', { class: 'actions' },
            h('button', { class: 'small', onclick: () => download(f, v.id) }, 'Download'),
            h('button', { class: 'small', onclick: async () => {
              if (!await confirmBox('Restore this version?', 'The current content is kept as a new version, so nothing is lost.', 'Restore')) return;
              try { await api('POST', '/files/' + encodeURIComponent(f.id) + '/restore', { version: v.id }); toast('Version restored'); closeModal(); if (reload) reload(); }
              catch (e) { toast(friendly(e), 'err'); }
            } }, 'Restore')))) :
          h('tr', null, h('td', { colspan: 3, class: 'muted' }, 'No previous versions yet. Each edit keeps the version before it.')))),
    h('div', { class: 'modal-actions' }, h('button', { onclick: closeModal }, 'Close'))), { wide: true });
}

async function uploadFiles(src, dir, files, body) {
  if (!files.length) return;
  if (!(window.crypto && crypto.subtle)) { toast('Uploads need a secure (HTTPS) connection.', 'err'); return; }
  const prog = h('div', { class: 'progress' });
  body.prepend(prog);
  let n = 0;
  for (const file of files) {
    n++;
    prog.textContent = 'Uploading ' + file.name + ' (' + n + ' of ' + files.length + ')…';
    try {
      await uploadOne(src, dir, file, pct => { prog.textContent = 'Uploading ' + file.name + ' (' + n + ' of ' + files.length + ') ' + pct + '%'; });
    } catch (e) {
      toast('Could not upload ' + file.name + ': ' + friendly(e), 'err');
    }
  }
  prog.remove();
  toast(files.length === 1 ? 'Uploaded ' + files[0].name : 'Uploaded ' + files.length + ' files');
}

async function uploadOne(src, dir, file, onProgress) {
  const buf = await file.arrayBuffer();
  const digest = await crypto.subtle.digest('SHA-256', buf);
  const sha = [...new Uint8Array(digest)].map(b => b.toString(16).padStart(2, '0')).join('');
  const path = dir ? dir + '/' + file.name : file.name;
  const start = await api('POST', '/uploads', { source: src.id, path, size: file.size, sha256: sha, created: new Date(file.lastModified).toISOString() });
  if (start.status === 'exists') return;
  const id = start.uploadId;
  let offset = start.offset || 0;
  const CHUNK = 8 * 1024 * 1024;
  while (offset < file.size) {
    const chunk = buf.slice(offset, Math.min(offset + CHUNK, file.size));
    await api('PATCH', '/uploads/' + encodeURIComponent(id), chunk, { raw: true, headers: { 'Upload-Offset': String(offset), 'Content-Type': 'application/offset+octet-stream' } });
    offset += chunk.byteLength;
    onProgress(Math.round(offset / file.size * 100));
  }
  await api('POST', '/uploads/' + encodeURIComponent(id) + '/complete');
}

// ---------- photos ----------
// The old Photos page, by folder: used when the server has no photo index.
async function renderPhotoFolders(params, main) {
  const sources = (await sourcesList()).filter(s => s.type === 'device-upload' || s.type === 'gphotos-takeout' || s.type === 'icloud-local');
  if (!sources.length) {
    main.replaceChildren(pageHead('Photos'), pageEmpty('photos', 'No photo sources yet. Add a device-upload source for your iPhone, or a gphotos-takeout source for Google Photos.'));
    return;
  }
  const src = sources.find(s => s.id === params.get('source')) || sources[0];
  const path = params.get('path') || '';
  const tabs = h('div', { class: 'tabs' }, sources.map(s => h('button', { class: s.id === src.id ? 'active' : '', onclick: () => nav('photos', { source: s.id }) }, sourceName(s))));
  const parts = path ? path.split('/') : [];
  const crumbs = h('div', { class: 'crumbs' }, h('a', { href: '#', onclick: e => { e.preventDefault(); nav('photos', { source: src.id }); } }, 'All'));
  parts.forEach((p, i) => {
    crumbs.append(h('span', { class: 'sep' }, '›'));
    const sub = parts.slice(0, i + 1).join('/');
    crumbs.append(i === parts.length - 1 ? h('b', null, p) : h('a', { href: '#', onclick: e => { e.preventDefault(); nav('photos', { source: src.id, path: sub }); } }, p));
  });
  const body = h('div', null, h('p', { class: 'muted' }, 'Loading…'));
  main.replaceChildren(pageHead('Photos', h('span', { class: 'hint' }, (src.files || 0).toLocaleString() + ' items · ' + fmtBytes(src.bytes || 0))), tabs, crumbs, body);
  const r = await api('GET', '/files?source=' + encodeURIComponent(src.id) + '&path=' + encodeURIComponent(path));
  const items = (r.items || []);
  const folders = items.filter(f => f.isDir).sort((a, b) => b.name.localeCompare(a.name, undefined, { numeric: true }));
  const media = foldCompanions(items.filter(f => !f.isDir).sort((a, b) => new Date(b.modified) - new Date(a.modified)));
  body.replaceChildren();
  if (!items.length) {
    body.append(h('div', { class: 'empty' }, src.type === 'device-upload' ? 'No photos yet. Turn on backup in the HomeBackup app on your iPhone.' : 'No photos yet. Put your Takeout zip files in ' + ((src.options && src.options.inbox) || 'the inbox folder') + ' and sync.'));
    return;
  }
  if (folders.length) body.append(h('div', { class: 'chips' }, folders.map(f => h('button', { onclick: () => nav('photos', { source: src.id, path: f.path }) }, f.name))));
  if (media.length) body.append(h('div', { class: 'grid' }, Array.from(stackedTiles(media, f => {
    const img = f.media ? h('img', { alt: f.name, loading: 'lazy' }) : null;
    const tile = h('div', { class: 'tile', onclick: () => preview(f, { siblings: media }) }, h('div', { class: 'thumb' }, img || fileIcon(f)), h('div', { class: 'cap', title: f.name }, f.name));
    if (img) lazyThumb(img, f.id, 'small');
    return tile;
  }))));
}

// ---------- timeline ----------
// Capture times come as the wall clock where the picture was taken
// ("2024-05-14T10:22:33", no zone) and are shown as they are.
function wallDate(s) {
  const m = /^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)/.exec(s || '');
  return m ? new Date(+m[1], +m[2] - 1, +m[3], +m[4], +m[5], +m[6]) : null;
}
function monthTitle(key) {
  const [y, m] = key.split('-');
  return new Date(+y, +m - 1, 1).toLocaleDateString(undefined, { month: 'long', year: 'numeric' });
}
function fmtDuration(sec) {
  sec = Math.round(sec || 0);
  const m = Math.floor(sec / 60), s = sec % 60;
  return m >= 60 ? Math.floor(m / 60) + ':' + String(m % 60).padStart(2, '0') + ':' + String(s).padStart(2, '0') : m + ':' + String(s).padStart(2, '0');
}

// The server sends 4 x 4 colours for each picture. As a tiny bitmap that
// the browser stretches over the tile, they make a blurred stand-in until
// the thumbnail is there.
function placeholderURL(b64) {
  let rgb;
  try { rgb = atob(b64); } catch { return ''; }
  if (rgb.length !== 48) return '';
  const b = new Uint8Array(102);
  const v = new DataView(b.buffer);
  b[0] = 0x42; b[1] = 0x4D;
  v.setUint32(2, 102, true); v.setUint32(10, 54, true); v.setUint32(14, 40, true);
  v.setInt32(18, 4, true); v.setInt32(22, 4, true); v.setUint16(26, 1, true); v.setUint16(28, 24, true); v.setUint32(34, 48, true);
  for (let y = 0; y < 4; y++) for (let x = 0; x < 4; x++) {
    const src = (y * 4 + x) * 3, dst = 54 + ((3 - y) * 4 + x) * 3; // rows bottom-up, blue first
    b[dst] = rgb.charCodeAt(src + 2); b[dst + 1] = rgb.charCodeAt(src + 1); b[dst + 2] = rgb.charCodeAt(src);
  }
  return 'data:image/bmp;base64,' + btoa(String.fromCharCode(...b));
}

const TL_HEAD = 46; // height of a month's heading

async function renderPhotos(params, root, restore) {
  const main = h('section', null, h('p', { class: 'muted' }, 'Loading…'));
  root.replaceChildren(main);
  const collection = ['favorites', 'archive'].includes(params.get('collection')) ? params.get('collection') : 'timeline';
  const query = collection === 'timeline' ? '' : '?collection=' + collection;
  const target = params.get('album');
  const names = { timeline: 'Timeline', favorites: 'Favorites', archive: 'Archive' };
  const icons = { timeline: 'photos', favorites: 'star', archive: 'archive' };
  const tabs = h('nav', { class: 'photo-tabs', 'aria-label': 'Photo collections' },
    Object.entries(names).map(([key, name]) => {
      const qs = new URLSearchParams();
      if (key !== 'timeline') qs.set('collection', key);
      if (target) qs.set('album', target);
      return h('a', { href: '#/photos' + (qs.size ? '?' + qs : ''), 'aria-current': key === collection ? 'page' : null }, glyph(icons[key]), name);
    }));
  let tl;
  try { tl = await api('GET', '/timeline' + query); }
  catch (e) {
    if (!main.isConnected) return;
    if (e.status === 404) return renderPhotoFolders(params, main);
    throw e;
  }
  if (!main.isConnected) return;
  const months = (tl.months || []).map(m => ({ key: m.month, count: m.count, items: null, loading: null, shown: false }));
  if (!months.length) {
    const empty = { timeline: 'No pictures in your timeline yet.', favorites: 'Star a photo or video to find it here.', archive: 'Archived pictures appear here and stay available in search and albums.' };
    main.replaceChildren(pageHead('Photos'), tabs, pageEmpty(icons[collection], empty[collection]));
    return;
  }
  const years = months[months.length - 1].key.slice(0, 4) + (months[0].key.slice(0, 4) !== months[months.length - 1].key.slice(0, 4) ? ' – ' + months[0].key.slice(0, 4) : '');
  const holder = h('div');
  const list = h('div', { class: 'tl' });
  const sel = selectionFor(list, holder, () => names[collection], { target, collection });
  if (target) sel.toggle();
  const scrub = h('div', { class: 'tl-scrub', 'aria-hidden': 'true' });
  const bubble = h('div', { class: 'tl-bubble hidden' });
  main.replaceChildren(
    pageHead('Photos', h('span', { class: 'hint' }, tl.total.toLocaleString() + ' photos and videos · ' + years), h('button', { class: 'small', onclick: sel.toggle }, 'Select')),
    tabs, holder, list, scrub, bubble);

  for (const m of months) {
    m.grid = h('div', { class: 'tl-grid' });
    m.el = h('section', { class: 'tl-month' }, h('h2', null, monthTitle(m.key), h('small', null, m.count.toLocaleString())), m.grid);
    m.el._month = m;
    list.append(m.el);
  }

  // Every tile is a square, so the height of a month follows from its count
  // and the whole page can be laid out before any picture is loaded.
  let cols = 0, tile = 0, gap = 0;
  function layout() {
    const W = list.clientWidth;
    if (!W) return;
    gap = W < 600 ? 2 : 4;
    cols = Math.max(3, Math.round(W / (W < 600 ? 115 : 175)));
    tile = (W - gap * (cols - 1)) / cols;
    list.style.setProperty('--tl-cols', cols);
    list.style.setProperty('--tl-gap', gap + 'px');
    let top = 0;
    for (const m of months) {
      const rows = Math.ceil(m.count / cols);
      m.height = rows * tile + (rows - 1) * gap;
      m.grid.style.height = m.height.toFixed(1) + 'px';
      m.top = top;
      top += TL_HEAD + m.height + 18;
    }
    list._total = top;
    drawScrub();
  }

  function load(m) {
    if (!m.loading) {
      m.loading = api('GET', '/timeline/' + m.key + query).then(r => { m.items = r.items || []; return m.items; })
        .catch(e => { m.loading = null; throw e; });
    }
    return m.loading;
  }

  function tileOf(m, it, i) {
    const t = baseTile(it);
    const d = wallDate(it.t);
    const prev = i > 0 ? m.items[i - 1].t.slice(0, 10) : '';
    if (d && it.t.slice(0, 10) !== prev) {
      t.append(h('span', { class: 'tl-day' }, d.toLocaleDateString(undefined, { weekday: 'short', month: 'short', day: 'numeric' })));
    }
    if (it.stack) {
      t.append(h('button', { class: 'stack-badge', title: 'Show the ' + (it.stack.count - 1) + ' similar ' + (it.stack.count === 2 ? 'picture' : 'pictures'),
        onclick: e => { e.stopPropagation(); openViewer(timelineSeq(m, i), { stack: it.stack.id }); } }, '+' + (it.stack.count - 1)));
    }
    t.addEventListener('click', () => openViewer(timelineSeq(m, i)));
    return t;
  }

  // A sequence for the viewer: next and previous run across months.
  function timelineSeq(m, i) {
    let mi = months.indexOf(m), idx = i;
    return {
      get item() { return months[mi].items[idx]; },
      collection,
      async step(dir) {
        let nm = mi, ni = idx + dir;
        while (ni < 0 || ni >= months[nm].items.length) {
          nm += dir;
          if (nm < 0 || nm >= months.length) return false;
          await load(months[nm]);
          ni = dir > 0 ? 0 : months[nm].items.length - 1;
          if (months[nm].items.length) break;
        }
        mi = nm; idx = ni;
        return true;
      },
      // Where the picture is on the page, to scroll back to it on closing.
      reveal() {
        const mm = months[mi];
        const y = list.getBoundingClientRect().top + window.scrollY + mm.top + TL_HEAD + Math.floor(idx / cols) * (tile + gap);
        if (y < window.scrollY || y + tile > window.scrollY + window.innerHeight) window.scrollTo(0, Math.max(0, y - window.innerHeight / 3));
      },
    };
  }

  async function show(m) {
    if (m.shown) return;
    m.shown = true;
    try {
      const items = await load(m);
      if (!m.shown) return; // scrolled away meanwhile
      m.grid.replaceChildren(...items.map((it, i) => tileOf(m, it, i)));
      sel.paint();
    } catch (e) {
      m.shown = false;
      if (e.status !== 401) m.grid.replaceChildren(h('div', { class: 'error' }, friendly(e)));
    }
  }
  function hide(m) {
    m.shown = false;
    m.grid.replaceChildren();
  }

  // Months near the window are filled in; the rest are empty boxes of the
  // right height. A month is filled only if it stays near for a moment, so
  // flinging past years of pictures does not fetch them all.
  const near = new Set();
  const io = new IntersectionObserver(entries => {
    for (const e of entries) {
      const m = e.target._month;
      if (e.isIntersecting) {
        near.add(m);
        setTimeout(() => { if (near.has(m)) show(m); }, m.items ? 0 : 150);
      } else {
        near.delete(m);
        hide(m);
      }
    }
  }, { rootMargin: '1400px 0px' });
  months.forEach(m => io.observe(m.el));

  // The scrubber: years down the right edge; drag or click to jump.
  function monthAt(y) {
    let lo = 0, hi = months.length - 1;
    while (lo < hi) { const mid = (lo + hi + 1) >> 1; if (months[mid].top <= y) lo = mid; else hi = mid - 1; }
    return months[lo];
  }
  function drawScrub() {
    const H = scrub.clientHeight;
    if (!H || !list._total) return;
    const marks = [];
    let lastY = -100, lastYear = '';
    for (const m of months) {
      const year = m.key.slice(0, 4);
      if (year === lastYear) continue;
      lastYear = year;
      const y = m.top / list._total * H;
      if (y - lastY < 16) continue; // no room for this year's label
      lastY = y;
      marks.push(h('span', { style: 'top:' + y.toFixed(1) + 'px' }, year));
    }
    scrub.replaceChildren(...marks, h('i', { class: 'tl-thumb' }));
    placeThumb();
  }
  function placeThumb() {
    const thumb = scrub.querySelector('.tl-thumb');
    if (!thumb || !list._total) return;
    const y = Math.max(0, window.scrollY - (list.getBoundingClientRect().top + window.scrollY));
    thumb.style.top = Math.min(1, y / list._total) * scrub.clientHeight + 'px';
  }
  let dragging = false;
  function scrubTo(e) {
    const r = scrub.getBoundingClientRect();
    const f = Math.min(1, Math.max(0, (e.clientY - r.top) / r.height));
    const y = f * list._total;
    const m = monthAt(y);
    bubble.textContent = monthTitle(m.key);
    bubble.style.top = Math.min(window.innerHeight - 40, Math.max(8, e.clientY - 14)) + 'px';
    bubble.classList.remove('hidden');
    window.scrollTo(0, list.getBoundingClientRect().top + window.scrollY + y);
  }
  scrub.addEventListener('pointerdown', e => { dragging = true; scrub.setPointerCapture(e.pointerId); scrubTo(e); e.preventDefault(); });
  scrub.addEventListener('pointermove', e => { if (dragging) scrubTo(e); });
  const endDrag = () => { dragging = false; bubble.classList.add('hidden'); };
  scrub.addEventListener('pointerup', endDrag);
  scrub.addEventListener('pointercancel', endDrag);

  let ticking = false;
  const onScroll = () => { if (!ticking) { ticking = true; requestAnimationFrame(() => { ticking = false; placeThumb(); }); } };
  let lastW = 0;
  const onResize = () => { if (Math.abs(list.clientWidth - lastW) > 1) { lastW = list.clientWidth; layout(); } else drawScrub(); };
  window.addEventListener('scroll', onScroll, { passive: true });
  window.addEventListener('resize', onResize);
  onLeave(() => { io.disconnect(); window.removeEventListener('scroll', onScroll); window.removeEventListener('resize', onResize); });
  lastW = list.clientWidth;
  layout();

  const refresh = () => {
    const redraw = () => { if (main.isConnected) route({ scrollY: window.scrollY }); };
    if (viewer) viewer.refreshPhotos = redraw;
    else redraw();
  };
  window.addEventListener('hb-photo-state', refresh);
  onLeave(() => window.removeEventListener('hb-photo-state', refresh));
  if (Number.isFinite(restore?.scrollY)) {
    window.scrollTo(0, restore.scrollY);
    return;
  }

  // #/photos?at=2024-05 opens at that month.
  const at = params.get('at');
  const start = at && months.find(m => m.key <= at);
  if (start) window.scrollTo(0, list.getBoundingClientRect().top + window.scrollY + start.top);
}

// ---------- viewer ----------
// One picture or video on the whole window, with next and previous, and a
// panel of what is known about it. A sequence says what "next" is:
//   seq.item        the current { id, video }
//   seq.step(dir)   moves by one; resolves to false at the end
//   seq.reveal()    (optional) scrolls the page to the current item
function listSeq(files, i) {
  return {
    get item() { const f = files[i]; return { id: f.id, video: f.media === 'video', file: f }; },
    async step(dir) { if (i + dir < 0 || i + dir >= files.length) return false; i += dir; return true; },
    get position() { return files.length > 1 ? (i + 1) + ' of ' + files.length : ''; },
  };
}

let viewer = null;

function closeViewer(silent) {
  if (!viewer) return;
  const v = viewer;
  viewer = null;
  document.removeEventListener('keydown', v.onKey, true);
  window.removeEventListener('popstate', v.onPop);
  v.el.remove();
  document.body.classList.remove('viewing');
  if (!silent) {
    if (history.state && history.state.viewer) history.back();
    const base = v.seqs[0];
    if (base.reveal) base.reveal();
    v.refreshPhotos?.();
  }
}

function openViewer(seq, opts = {}) {
  closeViewer(true);
  const stage = h('div', { class: 'pv-stage' });
  const title = h('div', { class: 'pv-title' });
  const panel = h('aside', { class: 'pv-info' });
  const extra = h('span', { class: 'row' }); // buttons that depend on the picture
  const prev = h('button', { class: 'pv-nav prev', 'aria-label': 'Previous', onclick: () => step(-1) }, '‹');
  const next = h('button', { class: 'pv-nav next', 'aria-label': 'Next', onclick: () => step(1) }, '›');
  const infoPref = { get on() { try { return localStorage.getItem('hb.info') === '1'; } catch { return false; } }, set on(v) { try { localStorage.setItem('hb.info', v ? '1' : '0'); } catch {} } };
  const el = h('div', { class: 'pv' + (infoPref.on ? ' with-info' : ''), role: 'dialog', 'aria-modal': 'true' },
    h('div', { class: 'pv-top' },
      h('button', { class: 'pv-btn', 'aria-label': 'Close', onclick: () => closeViewer() }, '✕'),
      title, h('div', { class: 'pv-actions' }, extra,
        h('button', { class: 'pv-btn', title: 'Details (i)', onclick: () => { infoPref.on = el.classList.toggle('with-info'); } }, 'ⓘ Info'))),
    h('div', { class: 'pv-body' }, h('div', { class: 'pv-main' }, prev, stage, next), panel));
  const v = viewer = { el, seqs: [seq], shown: 0 };
  const cur = () => v.seqs[v.seqs.length - 1];

  async function step(dir) {
    const s = cur();
    try { if (await s.step(dir)) show(); }
    catch (e) { toast(friendly(e), 'err'); }
  }

  function media(item, info) {
    const video = info ? info.file.media === 'video' : item.video;
    if (video) {
      if (!mediaCookie) {
        return h('div', { class: 'empty' }, 'Playing videos here needs cookies. ', info ? h('button', { onclick: () => download(info.file) }, 'Download it instead') : null);
      }
      const vid = h('video', { controls: true, autoplay: true, playsinline: true, poster: thumbURL(item.id, 'large'), src: API + '/files/' + encodeURIComponent(item.id) + '/content?inline=1' });
      vid.addEventListener('error', () => {
        vid.replaceWith(h('div', { class: 'empty' }, 'This browser cannot play this video. ', info ? h('button', { onclick: () => download(info.file) }, 'Download it') : null));
      });
      return vid;
    }
    const img = h('img', { alt: '' });
    loadThumb(img, item.id, 'large');
    // A big window gets a sharper picture once the first one is up.
    if (mediaCookie && Math.max(window.innerWidth, window.innerHeight) * (window.devicePixelRatio || 1) > 1400) {
      const sharp = new Image();
      sharp.onload = () => { if (img.isConnected) img.src = sharp.src; };
      sharp.src = thumbURL(item.id, 'xl');
    }
    return img;
  }

  async function show() {
    const s = cur();
    const item = s.item;
    const mine = ++v.shown;
    stage.replaceChildren(media(item, null));
    title.replaceChildren(s.position ? h('span', { class: 'pv-pos' }, s.position) : null);
    extra.replaceChildren(v.seqs.length > 1 ? h('button', { class: 'pv-btn', onclick: () => { v.seqs.pop(); show(); } }, '← All photos') : null);
    panel.replaceChildren(h('p', { class: 'muted' }, 'Loading…'));
    let info;
    try { info = await api('GET', '/files/' + encodeURIComponent(item.id) + '/info'); }
    catch (e) {
      if (e.status !== 404 || !item.file) { if (mine === v.shown) panel.replaceChildren(h('div', { class: 'error' }, friendly(e))); return; }
      info = { file: item.file }; // an older server
    }
    if (mine !== v.shown || viewer !== v) return;
    const f = info.file;
    const d = wallDate(info.taken);
    title.replaceChildren(
      h('b', null, d ? d.toLocaleDateString(undefined, { weekday: 'short', year: 'numeric', month: 'short', day: 'numeric' }) : f.name),
      d ? h('span', null, d.toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' })) : null,
      s.position ? h('span', { class: 'pv-pos' }, s.position) : null);
    const buttons = [];
    const details = infoPanel(info);
    const stack = opts.searchQuery ? item.file?.stack : s.collection ? item.stack : info.stack;
    if (info.taken) {
      buttons.push(photoStateButtons(f.id, 'favorite', !!info.favorite).toolbar, details.archiveButton);
    }
    if (v.seqs.length > 1) buttons.push(h('button', { class: 'pv-btn', onclick: () => { v.seqs.pop(); show(); } }, '← All photos'));
    else if (stack && stack.count > 1) buttons.push(h('button', { class: 'pv-btn', title: 'Similar pictures taken moments apart', onclick: () => openStack(stack.id, f.id) }, '+' + (stack.count - 1) + ' similar'));
    if (info.live && mediaCookie) {
      buttons.push(h('button', { class: 'pv-btn', title: 'Play the Live Photo', onclick: () => {
        const vid = h('video', { autoplay: true, playsinline: true, class: 'pv-live', src: API + '/files/' + encodeURIComponent(info.live.id) + '/content?inline=1' });
        const done = () => vid.remove();
        vid.addEventListener('ended', done);
        vid.addEventListener('error', done);
        stage.append(vid);
      } }, '◉ Live'));
    }
    buttons.push(h('button', { class: 'pv-btn pv-dl', onclick: () => download(f) }, 'Download'));
    extra.replaceChildren(...buttons);
    panel.replaceChildren(details.content);
  }

  async function openStack(id, fileId) {
    try {
      const filter = opts.searchQuery ? '?q=' + encodeURIComponent(opts.searchQuery) : seq.collection === 'timeline' ? '?collection=timeline' : '';
      const r = await api('GET', '/stacks/' + encodeURIComponent(id) + filter);
      const files = (r.items || []).map(m => m.file);
      if (files.length < 2) return;
      v.seqs.push(listSeq(files, Math.max(0, files.findIndex(x => x.id === fileId))));
      show();
    } catch (e) { toast(friendly(e), 'err'); }
  }

  v.onKey = e => {
    if (!$('#modal').classList.contains('hidden')) return; // a dialog is on top
    if (e.key === 'Escape') { e.stopPropagation(); closeViewer(); }
    else if (e.key === 'ArrowLeft') step(-1);
    else if (e.key === 'ArrowRight') step(1);
    else if (e.key === 'i' && !e.metaKey && !e.ctrlKey) { infoPref.on = el.classList.toggle('with-info'); }
  };
  v.onPop = () => { if (viewer === v) { closeViewer(true); v.refreshPhotos?.(); } };
  document.addEventListener('keydown', v.onKey, true);
  window.addEventListener('popstate', v.onPop);
  // The browser's Back button closes the viewer instead of leaving the page.
  history.pushState({ viewer: true }, '');

  let touch = null;
  stage.addEventListener('touchstart', e => { touch = e.touches.length === 1 ? { x: e.touches[0].clientX, y: e.touches[0].clientY } : null; }, { passive: true });
  stage.addEventListener('touchend', e => {
    if (!touch) return;
    const dx = e.changedTouches[0].clientX - touch.x, dy = e.changedTouches[0].clientY - touch.y;
    touch = null;
    if (Math.abs(dx) > 60 && Math.abs(dx) > 2 * Math.abs(dy)) step(dx < 0 ? 1 : -1);
    else if (dy > 90 && Math.abs(dy) > 2 * Math.abs(dx)) closeViewer();
  }, { passive: true });

  document.body.append(el);
  document.body.classList.add('viewing');
  if (opts.stack) openStack(opts.stack, seq.item.id).then(() => { if (v.seqs.length === 1) show(); });
  else show();
}

const DATE_NOTES = {
  source: 'As reported by the phone or by Google Photos.',
  name: 'The file has no capture date; this one is from its name.',
  nearby: 'The file has no capture date; this is when the shots numbered next to it were taken.',
  folder: 'The file has no capture date; it is shown in the month of its folder.',
  added: 'The file has no capture date; it is shown by when it was added.',
};

function infoPanel(info) {
  const f = info.file, l = info.labels;
  const d = wallDate(info.taken);
  const size = [info.width && info.height ? info.width.toLocaleString() + ' × ' + info.height.toLocaleString() : '', fmtBytes(f.size)].filter(Boolean).join(' · ');
  const folder = f.path.includes('/') ? f.path.slice(0, f.path.lastIndexOf('/')) : '';
  const coords = info.lat != null && info.lon != null ? info.lat.toFixed(5) + ', ' + info.lon.toFixed(5) : '';
  const go = (name, params) => {
    closeViewer(true);
    if (history.state && history.state.viewer) history.replaceState(null, '');
    nav(name, params);
  };
  const jump = d ? h('button', { class: 'small', onclick: () => go('photos', {
    at: info.taken.slice(0, 7), ...(info.archived ? { collection: 'archive' } : {}),
  }) }, info.archived ? 'Show in Archive' : 'Show in timeline') : null;
  const archive = info.taken ? photoStateButtons(f.id, 'archived', !!info.archived, archived => {
    info.archived = archived;
    if (jump) jump.textContent = archived ? 'Show in Archive' : 'Show in timeline';
  }) : null;
  const content = h('div', null,
    d ? h('div', { class: 'pv-when' },
      h('b', null, d.toLocaleDateString(undefined, { weekday: 'long', year: 'numeric', month: 'long', day: 'numeric' })),
      info.dateFrom === 'folder' ? null : h('div', null, d.toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit', second: '2-digit' }) + (info.zone ? ' (UTC' + info.zone + ')' : '')),
      DATE_NOTES[info.dateFrom] ? h('div', { class: 'hint' }, DATE_NOTES[info.dateFrom]) : null) : null,
    info.note ? h('p', { class: 'pv-caption', title: info.from === 'google-photos' ? 'The description from Google Photos' : 'Your description' }, '“' + info.note + '”') : null,
    l && l.caption ? h('p', { class: 'pv-caption' }, l.caption) : null,
    l && (l.tags || []).length ? h('div', { class: 'tagchips' }, l.tags.map(t => h('button', { onclick: () => go('search', { tag: t }) }, t))) : null,
    l && l.text ? h('p', { class: 'hint', style: 'margin-top:8px' }, 'Text in the picture: ' + l.text) : null,
    !l && f.media ? h('p', { class: 'hint' }, 'Not described yet.') : null,
    h('dl', { class: 'kv' },
      info.camera ? [h('dt', null, 'Camera'), h('dd', null, info.camera)] : null,
      h('dt', null, 'Size'), h('dd', null, size),
      info.duration ? [h('dt', null, 'Length'), h('dd', null, fmtDuration(info.duration))] : null,
      coords ? [h('dt', null, 'Place'), h('dd', null,
        info.place ? h('a', { href: '#', title: 'Every picture taken there', onclick: e => { e.preventDefault(); go('place', { key: info.place.key }); } }, info.place.label) : coords, ' · ',
        h('a', { href: '#', onclick: e => { e.preventDefault(); go('map', { lat: info.lat, lon: info.lon, z: 13, pin: 1 }); } }, 'map'),
        info.placeFrom === 'nearby' ? h('div', { class: 'hint small' }, 'A guess: the file does not say where it was taken; pictures taken around the same time were taken here.')
          : info.placeFrom === 'model' ? h('div', { class: 'hint small' }, 'A guess by the model' + (info.placeWhy ? ': ' + info.placeWhy : '') + '. The file does not say where it was taken.')
          : info.place ? h('div', { class: 'hint small' }, coords) : null)] : null,
      !coords && info.placeIdea ? [h('dt', null, 'Place'), h('dd', null, 'Perhaps ' + info.placeIdea.label,
        h('div', { class: 'hint small' }, 'The model\'s idea' + (info.placeIdea.why ? ': ' + info.placeIdea.why : '') + '. None of your other pictures were taken there, so it is not on the map.'))] : null,
      (info.albums || []).length ? [h('dt', null, info.albums.length === 1 ? 'Google Photos album' : 'Google Photos albums'), h('dd', null, info.albums.join(', '))] : null,
      (info.faces || []).length ? [h('dt', null, 'People'), h('dd', null, facesRow(info, go))] : null,
      (info.people || []).length ? [h('dt', null, (info.faces || []).length ? 'Named in Google Photos' : 'People'), h('dd', null, info.people.join(', '))] : null,
      h('dt', null, 'File'), h('dd', { class: 'small', style: 'overflow-wrap:anywhere' }, f.name),
      h('dt', null, 'Folder'), h('dd', { class: 'small', style: 'overflow-wrap:anywhere' }, h('a', { href: '#', onclick: e => { e.preventDefault(); go('files', { source: f.source, path: folder }); } }, folder || '(top level)')),
      info.live ? [h('dt', null, 'Live Photo'), h('dd', null, h('button', { class: 'small', onclick: () => download(info.live) }, 'Download the video'))] : null,
      info.copies > 1 ? [h('dt', null, 'Copies'), h('dd', null, info.copies + ' files have this content')] : null),
    h('div', { class: 'row', style: 'margin-top:14px;flex-wrap:wrap' },
      h('button', { class: 'small', onclick: () => download(f) }, 'Download'),
      archive?.details,
      h('button', { class: 'small', onclick: () => chooseAlbum([f.id]).catch(e => toast(friendly(e), 'err')) }, 'Add to album…'),
      h('button', { class: 'small', onclick: () => shareDialog([f], f.name) }, 'Share…'),
      h('button', { class: 'small', onclick: () => showVersions(f) }, 'Versions'),
      jump));
  return { content, archiveButton: archive?.toolbar };
}

// ---------- search ----------
// What the photo index says about a file: a caption and tags to search by.
async function showLabels(el, f, known) {
  let l = known;
  if (!l) {
    try { l = await api('GET', '/files/' + encodeURIComponent(f.id) + '/labels'); } catch { return; }
  }
  if (!l || (!l.caption && !(l.tags || []).length)) return;
  el.replaceChildren(
    l.caption ? h('p', null, l.caption) : null,
    (l.tags || []).length ? h('div', { class: 'tagchips' }, l.tags.map(t => h('button', { onclick: () => { closeModal(); nav('search', { tag: t }); } }, t))) : null,
    l.text ? h('p', { class: 'hint', style: 'margin-top:8px' }, 'Text in the picture: ' + l.text) : null);
}

function searchProgress(st) {
  if (!st.enabled) return '';
  const parts = [(st.indexed || 0).toLocaleString() + ' photos and videos described'];
  if (st.running && st.pending) parts.push(st.pending.toLocaleString() + ' more in progress');
  if (st.lastError) parts.push('paused: the model server is not answering');
  return parts.join(' · ');
}

const PAGE = 120;

// Similar pictures taken moments apart are shown as one tile with "+N".
// The badge opens the others right after it; clicking again closes them.
// loadOthers returns the tiles of the other pictures (a promise).
function addStackBadge(tile, others, loadOthers) {
  if (others < 1) return;
  let open = null;
  const badge = h('button', { class: 'stack-badge', title: 'Show ' + others + ' similar ' + (others === 1 ? 'picture' : 'pictures') }, '+' + others);
  badge.addEventListener('click', async e => {
    e.stopPropagation();
    if (open) {
      open.forEach(t => t.remove());
      open = null;
      badge.textContent = '+' + others;
      tile.classList.remove('stack-open');
      return;
    }
    badge.disabled = true;
    try {
      open = await loadOthers();
      open.forEach(t => t.classList.add('stack-member'));
      tile.after(...open);
      badge.textContent = '−';
      tile.classList.add('stack-open');
    } catch (ex) {
      toast(friendly(ex), 'err');
    } finally {
      badge.disabled = false;
    }
  });
  tile.querySelector('.thumb').append(badge);
}

function resultTile(it, files, searchQuery) {
  const f = it.file;
  if (searchQuery) f.stack = it.stack; // viewer navigation uses the same filtered stack size as the grid
  const img = h('img', { alt: it.caption || f.name, loading: 'lazy' });
  const tile = h('div', { class: 'tile', title: f.path, onclick: () => preview(f, { labels: it, siblings: files, searchQuery }) },
    h('div', { class: 'thumb' }, img),
    h('div', { class: 'cap desc' }, it.caption || f.name));
  lazyThumb(img, f.id, 'small');
  tile._file = f;
  if (it.stack) {
    addStackBadge(tile, it.stack.count - 1, async () => {
      const r = await api('GET', '/stacks/' + encodeURIComponent(it.stack.id) + (searchQuery ? '?q=' + encodeURIComponent(searchQuery) : ''));
      return (r.items || []).filter(m => m.file.id !== f.id).map(m => resultTile({ ...m, stack: null }, files, searchQuery));
    });
  }
  return tile;
}

// A Live Photo is a picture plus a short video with the same name, and an
// edited picture has an .AAE file beside it. Shown as files they triple the
// grid, so they are folded into their picture: f.companions lists them.
function foldCompanions(files) {
  const stem = n => { const i = n.lastIndexOf('.'); return i > 0 ? n.slice(0, i) : n; };
  const photos = new Map();
  for (const f of files) if (f.media === 'photo' && !photos.has(stem(f.name))) photos.set(stem(f.name), f);
  const out = [];
  for (const f of files) {
    const p = photos.get(stem(f.name));
    const sidecar = /\.aae$/i.test(f.name);
    if (p && p !== f && (f.media === 'video' || sidecar)) (p.companions = p.companions || []).push(f);
    else out.push(f);
  }
  return out;
}

// In a folder listing every picture of a stack is present: show the cover
// and keep the rest behind its badge. makeTile turns a file into a tile.
function* stackedTiles(files, makeTile) {
  const groups = new Map();
  for (const f of files) {
    if (!f.stack) continue;
    if (!groups.has(f.stack.id)) groups.set(f.stack.id, []);
    groups.get(f.stack.id).push(f);
  }
  const done = new Set();
  for (const f of files) {
    const g = f.stack && groups.get(f.stack.id);
    if (!g || g.length < 2) { yield makeTile(f); continue; }
    if (done.has(f.stack.id)) continue;
    done.add(f.stack.id);
    const cover = g.find(m => m.stack.cover) || g[0];
    const tile = makeTile(cover);
    addStackBadge(tile, g.length - 1, async () => g.filter(m => m !== cover).map(makeTile));
    yield tile;
  }
}

// Every picture with one tag (or of one kind), a page at a time.
async function renderTag(params, main) {
  const tag = params.get('tag') || '', kind = params.get('kind') || '';
  const title = tag || (KIND_NAMES[kind] || kind);
  const info = h('p', { class: 'hint' }, 'Loading…');
  const grid = h('div', { class: 'grid' });
  const more = h('div', { class: 'more-row' });
  const holder = h('div');
  const sel = selectionFor(grid, holder, () => title);
  main.replaceChildren(pageHead(title, h('button', { class: 'small', onclick: sel.toggle }, 'Select'), h('a', { href: '#/explore', class: 'small' }, '← Explore')), info, holder, grid, more);
  const files = [];
  let offset = 0;
  const load = async () => {
    more.replaceChildren(h('span', { class: 'muted' }, 'Loading…'));
    const r = await api('GET', '/search?limit=' + PAGE + '&offset=' + offset + (tag ? '&tag=' + encodeURIComponent(tag) : '') + (kind ? '&kind=' + encodeURIComponent(kind) : ''));
    const items = r.items || [];
    items.forEach(it => files.push(it.file));
    grid.append(...items.map(it => resultTile(it, files)));
    offset += items.length;
    info.textContent = r.total ? r.total.toLocaleString() + (r.total === 1 ? ' picture' : ' pictures') + ', newest folder first. Similar shots are grouped behind a +.' : 'Nothing here.';
    more.replaceChildren(offset < r.total ? h('button', { onclick: () => load().catch(e => toast(friendly(e), 'err')) }, 'Show more (' + (r.total - offset).toLocaleString() + ' left)') : '');
  };
  await load();
}

async function exportSearchFeedback() {
  try {
    const res = await api('GET', '/search/feedback', undefined, { raw: true });
    const url = URL.createObjectURL(await res.blob());
    const link = h('a', { href: url, download: 'search-feedback.jsonl' });
    document.body.append(link); link.click(); link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
  } catch (e) { toast(friendly(e), 'err'); }
}

const modelOperations = {
  interpret: 'Interpret query', translate: 'Translate query', 'embed-query': 'Embed query',
  'embed-documents': 'Embed descriptions', describe: 'Describe photo', 'compare-shots': 'Compare photos',
  categorize: 'Categorize tags', locate: 'Identify place',
};

function modelTime(ms) {
  return ms < 1000 ? ms.toLocaleString() + ' ms' : (ms / 1000).toLocaleString(undefined, { maximumFractionDigits: 1 }) + ' s';
}

function modelCallRow(c) {
  const counts = [];
  if (c.inputTokens != null) counts.push(c.inputTokens.toLocaleString() + ' input');
  if (c.outputTokens != null) counts.push(c.outputTokens.toLocaleString() + ' output');
  if (c.totalTokens != null) counts.push(c.totalTokens.toLocaleString() + ' total tokens');
  if (c.estimatedInputTokens) counts.push('≈' + c.estimatedInputTokens.toLocaleString() + ' input tokens (estimated)');
  if (!counts.length) counts.push('Token count unavailable');
  let reply = c.response;
  if (reply && (reply.trim().startsWith('{') || reply.trim().startsWith('['))) {
    try { reply = JSON.stringify(JSON.parse(reply), null, 2); } catch { /* partial or plain text */ }
  }
  return h('details', { class: 'model-call' },
    h('summary', null, h('span', null, modelOperations[c.operation] || c.operation),
      h('span', { class: c.failure ? 'error' : 'hint' }, c.failure || counts.join(' · '), ' · ', modelTime(c.durationMs))),
    h('div', { class: 'model-call-body' }, h('p', { class: 'hint' }, c.model, ' · ', new Date(c.at).toLocaleString()),
      c.failure ? h('p', { class: 'hint' }, counts.join(' · ')) : null,
      c.tokensPerSecond ? h('p', { class: 'hint' }, c.tokensPerSecond.toLocaleString(undefined, { maximumFractionDigits: 1 }) + ' tokens/s') : null,
      c.firstTokenMs != null ? h('p', { class: 'hint' }, 'First token in ' + modelTime(Math.round(c.firstTokenMs))) : null,
      c.estimatedInputTokens ? h('p', { class: 'hint' }, 'The embedding server omitted a usable count. This estimate uses one token per four input characters, including the model prefix.') : null,
      reply ? h('pre', null, reply) : null, c.truncated ? h('small', { class: 'hint' }, 'Response preview ends here.') : null));
}

function searchModelTrace(batches, details) {
  const calls = batches.flatMap(b => b.calls);
  const reported = calls.filter(c => c.totalTokens != null);
  const tokens = reported.reduce((n, c) => n + c.totalTokens, 0);
  const estimate = calls.reduce((n, c) => n + (c.estimatedInputTokens || 0), 0);
  const counts = [calls.length + (calls.length === 1 ? ' call' : ' calls')];
  if (reported.length) counts.push(tokens.toLocaleString() + ' reported tokens');
  if (estimate) counts.push('≈' + estimate.toLocaleString() + ' estimated input tokens');
  details.hidden = false;
  details.replaceChildren(h('summary', null, 'Model response & tokens', h('span', { class: 'hint' }, counts.join(' · '))),
    calls.length ? batches.filter(b => b.calls.length).map(b => h('section', null,
      h('h3', null, b.label), b.calls.map(modelCallRow))) : h('p', { class: 'hint' }, 'This search was answered locally without a model call.'));
}

async function renderModelUsage(params, main) {
  const workload = params.get('view') === 'indexing' ? 'indexing' : 'search';
  const body = h('div');
  const refresh = h('button', { class: 'small', onclick: () => load().catch(e => toast(friendly(e), 'err')) }, 'Refresh');
  const tabs = h('nav', { class: 'photo-tabs', 'aria-label': 'Model workload' },
    ['search', 'indexing'].map(k => h('a', { href: '#/model-usage?view=' + k, 'aria-current': k === workload ? 'page' : null },
      k === 'search' ? 'Search queries' : 'Photo indexing')));
  main.replaceChildren(pageHead('Model usage', h('a', { href: '#/search' }, 'Back to search'), refresh), tabs, body);
  async function load() {
    refresh.disabled = true;
    try {
      const data = await api('GET', '/search/usage');
      if (!body.isConnected) return;
      const rows = data.totals.filter(t => t.workload === workload);
      const calls = data.recent.filter(c => c.workload === workload);
      const sum = key => rows.reduce((n, t) => n + t[key], 0);
      const metric = (label, value, note) => h('div', { class: 'card usage-metric' },
        h('span', { class: 'metric-label' }, label), h('strong', null, value), h('span', { class: 'hint' }, note));
      body.replaceChildren(
        h('p', { class: 'hint' }, data.since ? 'HomeBackup activity since ' + new Date(data.since).toLocaleString() : 'Tracking starts with the next model request from HomeBackup.'),
        h('div', { class: 'usage-metrics' },
          metric('Model requests', sum('calls').toLocaleString(), sum('failed').toLocaleString() + ' failed'),
          metric('Reported tokens', sum('reportedCalls') ? sum('totalTokens').toLocaleString() : '—',
            sum('reportedCalls').toLocaleString() + (sum('reportedCalls') === 1 ? ' request' : ' requests') + ' with a reported total'),
          metric('Estimated embedding tokens', sum('estimatedInputTokens') ? '≈' + sum('estimatedInputTokens').toLocaleString() : '—', 'For inputs without a usable count')),
        rows.length ? h('section', null, h('h2', null, 'Usage by operation'),
          h('div', { class: 'table-scroll usage-table' }, h('table', null,
            h('thead', null, h('tr', null, ['Operation / model', 'Requests', 'Reported tokens', 'Estimated input', 'Avg. time'].map(t => h('th', { scope: 'col' }, t)))),
            h('tbody', null, rows.map(t => h('tr', null,
              h('td', null, modelOperations[t.operation] || t.operation, h('div', { class: 'hint' }, t.model)),
              h('td', { 'data-label': 'Requests' }, t.calls.toLocaleString()), h('td', { 'data-label': 'Reported tokens' }, t.reportedCalls ? t.totalTokens.toLocaleString() : '—',
                h('div', { class: 'hint' }, [t.inputCalls ? t.inputTokens.toLocaleString() + ' in' : '', t.outputCalls ? t.outputTokens.toLocaleString() + ' out' : ''].filter(Boolean).join(' · '))),
              h('td', { 'data-label': 'Estimated input' }, t.estimatedInputTokens ? '≈' + t.estimatedInputTokens.toLocaleString() : '—'),
              h('td', { 'data-label': 'Avg. time' }, modelTime(Math.round(t.durationMs / t.calls))))))))) : null,
        h('section', { class: 'card usage-recent' }, h('h2', null, 'Recent responses'),
          calls.length ? calls.map(modelCallRow) : h('p', { class: 'hint' },
            workload === 'search' ? 'Run a photo search to see its model calls here.' : 'Responses will appear when the indexer next calls a model.')));
    } finally { refresh.disabled = false; }
  }
  await load();
}

async function renderSearch(params, main) {
  if (!params.get('q') && (params.get('tag') || params.get('kind'))) return renderTag(params, main);
  const q = (params.get('q') || '').trim();
  const input = h('input', { type: 'search', value: q, placeholder: 'Describe what you are looking for: "kids at the beach", "birthday cake", "receipt"', 'aria-label': 'Search photos' });
  const form = h('form', { class: 'search-big', onsubmit: e => { e.preventDefault(); const v = input.value.trim(); nav('search', v ? { q: v } : null); } },
    input, h('button', { type: 'submit', class: 'primary' }, 'Search'));
  const info = h('p', { class: 'hint' });
  const body = h('div');
  main.replaceChildren(pageHead('Search', h('a', { href: '#/model-usage', class: 'small' }, 'Model usage'), h('button', { class: 'small', onclick: exportSearchFeedback }, 'Export feedback')), form, info, body);
  if (!q) setTimeout(() => input.focus(), 0);

  const st = await api('GET', '/search/status').catch(e => (e.status === 404 ? { enabled: false, old: true } : Promise.reject(e)));
  if (!st.enabled) {
    info.textContent = '';
    body.replaceChildren(h('div', { class: 'empty' }, st.old
      ? 'This server is too old for photo search. Update homebackupd.'
      : 'Photo search is not set up yet. Add a "search" section to homebackup.json on the server (see the README), then restart homebackupd.'));
    return;
  }
  info.textContent = searchProgress(st);
  if (!q) {
    const tags = st.topTags || [];
    body.replaceChildren(tags.length
      ? h('div', null, h('h3', null, 'Common in your photos'), h('div', { class: 'tagchips' }, tags.map(t => h('button', { onclick: () => nav('search', { tag: t.tag }) }, t.tag, h('span', { class: 'n' }, t.count.toLocaleString())))),
          h('p', { class: 'hint', style: 'margin-top:12px' }, h('a', { href: '#/explore' }, 'Explore everything →')))
      : h('div', { class: 'empty' }, 'Nothing is described yet. The server works through your photos in the background; come back in a while.'));
    return;
  }
  const sort = params.get('sort') || '';
  const limit = 60;
  const hidden = new Map(); // includes optimistic votes while the request is in flight
  const local = new Map(); // overrides responses that were already in flight
  const pending = new Set();
  let syncGrid = () => {};
  let generation = 0;
  let revision = 0;
  const hiddenSummary = h('summary');
  const hiddenList = h('div', { class: 'hidden-matches-list' });
  const review = h('details', { class: 'hidden-matches', hidden: true }, hiddenSummary, hiddenList);
  review.addEventListener('toggle', paintReview);
  const thinking = h('p', { class: 'thinking hidden' });
  const plan = h('div');
  const results = h('div', null, h('p', { class: 'muted' }, 'Searching…'));
  const tracePanel = h('details', { class: 'search-model-trace', hidden: true });
  body.replaceChildren(thinking, plan, tracePanel, review, results);
  const again = extra => nav('search', { q, ...(sort ? { sort } : {}), ...extra });

  function receiveHidden(rows, readRevision) {
    if (readRevision === revision && !pending.size) local.clear();
    hidden.clear();
    for (const row of rows || []) hidden.set(row.sha256, row);
    for (const [sha, row] of local) {
      if (row) hidden.set(sha, row); else hidden.delete(sha);
    }
    paintReview();
  }

  function paintReview() {
    review.hidden = !hidden.size;
    hiddenSummary.textContent = 'Hidden for this search (' + hidden.size + ')';
    if (!review.open) return;
    hiddenList.replaceChildren(...Array.from(hidden.values(), row => {
      const reason = h('select', { 'aria-label': 'Reason for hiding ' + row.label,
        disabled: pending.has(row.sha256), onchange: () => editHidden(row, 'bad', reason.value) },
        [['', 'Reason (optional)'], ['excluded-subject', 'Shows something I excluded'], ['missing-subject', 'Missing what I asked for'],
          ['wrong-caption', 'Description is wrong'], ['other', 'Other reason']].map(([v, label]) => h('option', { value: v }, label)));
      reason.value = row.reason || '';
      return h('div', { class: 'hidden-match' }, h('span', null, row.label), reason,
        h('button', { type: 'button', class: 'small', disabled: pending.has(row.sha256), onclick: () => editHidden(row, '') }, 'Undo'));
    }));
  }

  function writeVote(row, rating, reason = '') {
    return api('PUT', '/search/feedback/' + encodeURIComponent(row.id), { query: q, rating, reason, rank: row.rank, mode: row.mode });
  }

  async function editHidden(row, rating, reason = '') {
    if (pending.has(row.sha256) || !hidden.has(row.sha256)) return;
    pending.add(row.sha256);
    paintReview();
    try {
      await writeVote(row, rating, reason);
      revision++;
      if (rating === 'bad') {
        const updated = { ...row, reason };
        local.set(row.sha256, updated);
        hidden.set(row.sha256, updated);
        toast('Reason saved');
      } else {
        local.set(row.sha256, null);
        hidden.delete(row.sha256);
        const restored = syncGrid(row.sha256);
        toast('Poor match removed');
        // A previously saved vote can hide a photo before any page is loaded.
        if (!restored && results.isConnected) await run();
      }
    } catch (e) { toast(friendly(e), 'err'); }
    finally { pending.delete(row.sha256); paintReview(); }
  }

  function ratingButtons(it, mode, rank) {
    const row = { id: it.file.id, sha256: it.file.sha256, label: it.caption || it.file.name, rank, mode };
    const controls = h('div', { class: 'search-rating', role: 'group', 'aria-label': 'Rate this search result',
      onclick: e => e.stopPropagation() });
    const good = h('button', { type: 'button', class: 'small', 'aria-pressed': String(it.rating === 'good'),
      onclick: () => vote(it.rating === 'good' ? '' : 'good') }, 'Good match');
    const bad = h('button', { type: 'button', class: 'small', onclick: () => vote('bad') }, 'Poor match');
    async function vote(rating) {
      const sha = row.sha256;
      if (pending.has(sha)) return;
      pending.add(sha);
      good.disabled = bad.disabled = true;
      if (rating === 'bad') {
        revision++;
        local.set(sha, row);
        hidden.set(sha, row);
        const tile = controls.closest('.tile');
        const neighbor = tile?.nextElementSibling || tile?.previousElementSibling;
        const moveFocus = document.activeElement === bad;
        syncGrid();
        paintReview();
        if (moveFocus) (neighbor?.querySelector('.search-rating button:last-child') || hiddenSummary).focus({ preventScroll: true });
      }
      try {
        await writeVote(row, rating);
        revision++;
        it.rating = rating;
        good.setAttribute('aria-pressed', String(rating === 'good'));
        if (!results.isConnected) return;
        if (rating === 'bad') {
          toast('Hidden from this search. ', '', h('button', { class: 'small', onclick: () => editHidden(row, '') }, 'Undo'));
        } else toast(rating ? 'Good match saved' : 'Feedback removed');
      } catch (e) {
        if (rating === 'bad') {
          revision++;
          local.set(sha, null);
          hidden.delete(sha);
          syncGrid(sha);
        }
        toast(friendly(e), 'err');
      } finally {
        pending.delete(sha);
        good.disabled = bad.disabled = false;
        paintReview();
      }
    }
    controls.append(good, bad);
    return controls;
  }

  // What the request was taken to mean, and how to change it.
  function drawPlan(r) {
    const u = r.understood;
    if (!u) { plan.replaceChildren(); return; }
    const chips = [];
    for (const t of u.queries || []) chips.push(h('span', { class: 'chip' }, t));
    for (const word of u.excluded || []) chips.push(h('span', { class: 'chip when' }, 'Exclude ' + word));
    if (u.when) chips.push(h('span', { class: 'chip when' }, '🗓 ' + u.when));
    if (u.media) chips.push(h('span', { class: 'chip when' }, { video: 'Videos', screenshot: 'Screenshots', document: 'Documents' }[u.media] || u.media));
    if (u.camera) chips.push(h('span', { class: 'chip when' }, '📷 ' + u.camera));
    if (u.place) chips.push(h('span', { class: 'chip when' }, '📍 ' + u.place));
    for (const name of u.people || []) chips.push(h('span', { class: 'chip when' }, '👤 ' + name));
    const order = h('select', { class: 'sort', 'aria-label': 'Order', onchange: () => again({ sort: order.value }) },
      [['relevance', 'Best match first'], ['newest', 'Newest first'], ['oldest', 'Oldest first']].map(([v, t]) => h('option', { value: v, selected: v === u.sort }, t)));
    const shown = u.smart || (u.excluded || []).length || u.when || u.media || u.camera || u.place || (u.people || []).length;
    plan.replaceChildren(
      h('div', { class: 'planbar' },
        shown ? h('span', { class: 'hint' }, u.smart ? 'Looking for' : 'Searching') : null,
        shown ? chips : null, h('span', { class: 'grow' }), order),
      u.ask ? h('div', { class: 'askbox' },
        h('div', null, h('b', null, u.ask)),
        (u.options || []).length ? h('div', { class: 'tagchips', style: 'margin-top:8px' }, u.options.map(o => h('button', { onclick: () => nav('search', { q: o }) }, o))) : null,
        (() => {
          const ans = h('input', { placeholder: 'Or answer in your own words…', 'aria-label': 'Answer' });
          return h('form', { class: 'row', style: 'margin-top:8px', onsubmit: e => { e.preventDefault(); const a = ans.value.trim(); if (a) nav('search', { q: q + ' (' + a + ')' }); } }, ans, h('button', { type: 'submit', class: 'small' }, 'Search'));
        })()) : null);
  }

  function drawResults(r, readRevision) {
    const items = r.items || [];
    const notes = [];
    if (r.translated) notes.push('Searched for “' + r.translated + '”');
    if (r.mode === 'keyword') notes.push('The model server is not answering, so only exact words were matched');
    receiveHidden(r.hidden, readRevision);
    let total = r.total ?? items.length;
    let countedHidden = new Set((r.hidden || []).map(row => row.sha256));
    let after = '';
    const files = [];
    const loaded = new Map();
    const grid = h('div', { class: 'grid' });
    const holder = h('div');
    const sel = selectionFor(grid, holder, () => q);
    const share = h('button', { class: 'small', onclick: () => shareDialog(files, q) });
    const toolbar = h('div', { class: 'toolbar' }, h('button', { class: 'small', onclick: sel.toggle }, 'Select'), share);
    const empty = h('div', { class: 'empty' }, 'No matching photos to show.');
    const more = h('button', { onclick: async () => {
      more.disabled = true;
      try {
        const before = revision;
        const page = await api('GET', '/search?page=' + encodeURIComponent(r.page) + '&limit=' + limit + '&after=' + encodeURIComponent(after));
        if (!grid.isConnected) return;
        receiveHidden(page.hidden, before);
        total = page.total;
        countedHidden = new Set((page.hidden || []).map(row => row.sha256));
        append(page.items, page.offset);
        if (!page.items.length) more.hidden = true;
      } catch (e) {
        if (e.status === 410 && grid.isConnected) {
          toast('These results expired. Refreshing the search.');
          try { await run(); } catch (err) { toast(friendly(err), 'err'); }
        } else toast(friendly(e), 'err');
      } finally { more.disabled = false; }
    } }, 'Show more');

    function append(batch, offset) {
      for (const [i, it] of batch.entries()) {
        after = it.file.id;
        if (loaded.has(it.file.sha256)) continue;
        const tile = resultTile(it, files, q);
        tile.append(ratingButtons(it, r.mode, offset + i + 1));
        loaded.set(it.file.sha256, tile);
      }
      syncGrid();
    }

    syncGrid = restoredSHA => {
      files.length = 0;
      let visibleTotal = total;
      for (const [sha, tile] of loaded) {
        if (countedHidden.has(sha)) visibleTotal++;
        if (hidden.has(sha)) {
          visibleTotal--;
          if (tile.parentNode) {
            while (tile.nextElementSibling?.classList.contains('stack-member')) tile.nextElementSibling.remove();
            sel.forget(tile._file.id);
            tile.remove();
          }
        } else {
          files.push(tile._file);
        }
      }
      // Insert new or restored tiles in rank order without reloading existing thumbnails.
      let next = null;
      for (let i = files.length - 1; i >= 0; i--) {
        const tile = loaded.get(files[i].sha256);
        if (!tile.parentNode) grid.insertBefore(tile, next);
        next = tile;
      }
      info.textContent = [(files.length < visibleTotal ? 'Showing ' + files.length + ' of ' + visibleTotal : visibleTotal.toLocaleString()) +
        (visibleTotal === 1 ? ' result' : ' results'), ...notes, searchProgress(st)].filter(Boolean).join(' · ');
      share.textContent = 'Share these ' + files.length;
      more.hidden = !r.page || files.length >= visibleTotal;
      if (visibleTotal === 0) empty.textContent = hidden.size ? 'No matching photos to show.' :
        'Nothing matches “' + q + '”' + (st.running ? ' yet. Photos are still being described.' : '. Try other words.');
      empty.hidden = visibleTotal !== 0;
      toolbar.classList.toggle('hidden', !files.length);
      sel.paint();
      return loaded.has(restoredSHA);
    };
    results.replaceChildren(toolbar, holder, empty, grid, h('div', { class: 'more-row' }, more));
    append(items, 0);
  }

  const url = plain => '/search?q=' + encodeURIComponent(q) + '&limit=' + limit + (sort ? '&sort=' + sort : '') + (plain ? '&plain=1' : '');
  // First the quick answer, by the words as typed. When the request is a
  // sentence the model can read, its answer follows and takes over.
  async function run() {
    const current = ++generation;
    const batches = [];
    tracePanel.hidden = true;
    const fetchPass = async plain => {
      const r = await api('GET', url(plain));
      if (r.modelCalls && results.isConnected && current === generation) {
        batches.push({ label: plain ? 'Quick search' : 'Refined search', calls: r.modelCalls });
        searchModelTrace(batches, tracePanel);
      }
      return r;
    };
    const quickRevision = revision;
    const quick = await fetchPass(true);
    if (!results.isConnected || current !== generation) return;
    drawPlan(quick);
    drawResults(quick, quickRevision);
    if (!quick.canThink) return;
    let usedQuickResults = false;
    const rememberInteraction = () => { usedQuickResults = true; };
    results.addEventListener('click', rememberInteraction, true);
    thinking.replaceChildren(h('span', { class: 'dots' }), 'Working out what you mean…');
    thinking.classList.remove('hidden');
    try {
      let before = revision;
      let smart = await fetchPass(false);
      if (!results.isConnected || current !== generation) return;
      const apply = async () => {
        if (before !== revision) { before = revision; smart = await fetchPass(false); }
        if (!results.isConnected || current !== generation) return;
        drawPlan(smart);
        drawResults(smart, before);
        thinking.classList.add('hidden');
      };
      // Keep an active rating, selection or open page intact while the model finishes.
      if (usedQuickResults) thinking.replaceChildren(h('button', { class: 'small', onclick: () => apply().catch(e => toast(friendly(e), 'err')) }, 'Show refined results'));
      else await apply();
    } catch {
      thinking.classList.add('hidden'); // keep the quick answer if the model is unavailable
    } finally {
      results.removeEventListener('click', rememberInteraction, true);
    }
  }
  await run();
}

// ---------- albums ----------
function albumURL(id) {
  return '/albums/' + encodeURIComponent(id);
}

async function createAlbum(ids) {
  const title = await promptBox('New album', 'Album name', '', 'Create');
  if (!title) return;
  const album = await api('POST', '/albums', { title, add: ids });
  nav('albums', { id: album.id });
}

function automaticAlbumDialog(album) {
  const previous = album?.rule || {};
  const name = h('input', { required: true, maxlength: 200, value: album?.title || '' });
  const kind = h('select', null, [
    ['tag', 'Tag'], ['person', 'Person name'], ['place', 'Place'], ['date', 'Date range'],
  ].map(([value, label]) => h('option', { value }, label)));
  kind.value = previous.kind || 'tag';
  const value = h('input', { value: previous.value || '', required: true });
  const place = h('select', { required: true });
  const from = h('input', { type: 'date', value: previous.from || '' });
  const through = h('input', { type: 'date', value: previous.through || '' });
  const field = (label, control) => h('label', { class: 'album-field' }, label, control);
  const fields = h('div', { class: 'rule-fields' });
  const error = h('p', { class: 'error hidden', role: 'alert' });
  let placesLoaded = false;
  async function fillPlaces() {
    if (placesLoaded) return;
    place.replaceChildren(h('option', { value: '' }, 'Loading places…'));
    try {
      const result = await api('GET', '/places?limit=2000');
      const groups = [['Countries', result.countries], ['Regions', result.regions], ['Towns', result.towns]];
      place.replaceChildren(h('option', { value: '' }, result.located ? 'Choose a place' : 'No places in the library yet'),
        groups.filter(([, list]) => list.length).map(([label, list]) => h('optgroup', { label },
          list.map(g => h('option', { value: g.key }, g.label)))));
      if (previous.kind === 'place') {
        if (![...place.options].some(o => o.value === previous.value)) place.add(new Option(previous.value, previous.value));
        place.value = previous.value;
      }
      placesLoaded = true;
    } catch (e) {
      place.replaceChildren(h('option', { value: '' }, 'Places unavailable'));
      showError(e);
    }
  }
  function showError(e) {
    error.textContent = friendly(e);
    error.classList.remove('hidden');
  }
  function drawFields() {
    error.classList.add('hidden');
    if (kind.value === 'date') {
      fields.replaceChildren(field('From', from), field('Through', through),
        h('p', { class: 'hint' }, 'Dates are inclusive. You can leave one end open.'));
    } else if (kind.value === 'place') {
      fields.replaceChildren(field('Place', place));
      fillPlaces();
    } else {
      fields.replaceChildren(field(kind.value === 'tag' ? 'Tag to match' : 'Person name to match', value));
    }
  }
  kind.addEventListener('change', () => {
    value.value = kind.value === previous.kind ? previous.value || '' : '';
    drawFields();
  });
  const save = h('button', { type: 'submit', class: 'primary' }, album ? 'Save rule' : 'Create album');
  const form = h('form', { class: 'stack', onsubmit: async e => {
    e.preventDefault();
    const rule = { kind: kind.value };
    if (rule.kind === 'date') {
      if (!from.value && !through.value) { showError(new Error('Choose a start or end date.')); return; }
      if (from.value && through.value && from.value > through.value) { showError(new Error('The end date must be on or after the start date.')); return; }
      if (from.value) rule.from = from.value;
      if (through.value) rule.through = through.value;
    } else {
      rule.value = rule.kind === 'place' ? place.value : value.value.trim();
    }
    save.disabled = true;
    try {
      const result = await api(album ? 'PATCH' : 'POST', album ? albumURL(album.id) : '/albums', { title: name.value, rule });
      closeModal();
      if (album) route(); else nav('albums', { id: result.id });
    } catch (e) { save.disabled = false; showError(e); }
  } }, h('h2', null, album ? 'Edit automatic album' : 'New automatic album'),
  h('p', { class: 'hint' }, 'Pictures enter or leave this album as they match your rule.'),
  field('Album name', name), field('Match by', kind), fields, error,
  h('div', { class: 'modal-actions' }, h('button', { type: 'button', onclick: closeModal }, 'Cancel'), save));
  openModal(form);
  drawFields();
  name.focus();
}

async function chooseAlbum(ids) {
  const { albums } = await api('GET', '/albums');
  const manual = albums.filter(a => !a.imported && !a.rule);
  if (!manual.length) return createAlbum(ids);
  const select = h('select', { 'aria-label': 'Album' }, manual.map(a => h('option', { value: a.id }, a.title)));
  const save = h('button', { class: 'primary', onclick: async () => {
    save.disabled = true;
    try {
      await api('PATCH', albumURL(select.value), { add: ids });
      closeModal();
      toast('Added to ' + select.selectedOptions[0].textContent);
    } catch (e) { save.disabled = false; toast(friendly(e), 'err'); }
  } }, 'Add');
  openModal(h('div', { class: 'stack' }, h('h2', null, 'Add to album'), select,
    h('div', { class: 'modal-actions' },
      h('button', { onclick: () => createAlbum(ids).catch(e => toast(friendly(e), 'err')) }, 'New album…'),
      h('button', { onclick: closeModal }, 'Cancel'), save)));
  select.focus();
}

async function renderAlbums(params, main) {
  const id = params.get('id');
  const page = h('section', null, h('p', { class: 'muted' }, 'Loading…'));
  main.replaceChildren(page);
  if (!id) {
    let albums;
    try { ({ albums } = await api('GET', '/albums')); }
    catch (e) {
      if (e.code !== 'not_enabled') throw e;
      page.replaceChildren(pageHead('Albums'), pageEmpty('albums',
        'To use albums, enable the photo index in the server configuration.'));
      return;
    }
    const group = (title, list) => list.length ? h('section', { class: 'explore-group' },
      h('h2', null, title), h('div', { class: 'explore-row album-grid' }, list.map(a => {
        const img = a.cover ? h('img', { alt: '', loading: 'lazy' }) : null;
        if (img) lazyThumb(img, a.cover, 'small');
        return h('a', { class: 'explore-tile', href: '#/albums?id=' + encodeURIComponent(a.id) },
          img || glyph(a.rule ? 'auto' : 'albums'), h('div', { class: 'label' }, a.title, h('small', null, a.count.toLocaleString() + (a.count === 1 ? ' picture' : ' pictures'))));
      }))) : null;
    page.replaceChildren(pageHead('Albums', h('button', { onclick: () => automaticAlbumDialog() }, glyph('auto'), ' Automatic album'), h('button', { class: 'primary', onclick: () => createAlbum([]).catch(e => toast(friendly(e), 'err')) }, glyph('plus'), ' New album')),
      group('My albums', albums.filter(a => !a.imported && !a.rule)), group('Automatic albums', albums.filter(a => a.rule)), group('Google Takeout', albums.filter(a => a.imported)),
      albums.length ? null : pageEmpty('albums', 'Create an album or select pictures in Photos to start one.'));
    return;
  }
  const url = albumURL(id);
  const items = [];
  const grid = h('div', { class: 'tl-grid pg' });
  const holder = h('div');
  const more = h('div', { class: 'more-row' });
  const first = await api('GET', url + '?limit=200');
  const a = first.album;
  const remove = async ids => {
    if (!await confirmBox('Remove from album?', 'Remove the selected pictures from “' + a.title + '”? The files stay in your library.', 'Remove')) return;
    await api('PATCH', url, { remove: ids });
    route();
  };
  const sel = selectionFor(grid, holder, () => a.title, { remove: a.imported || a.rule ? null : remove });
  const action = (label, fn) => h('button', { class: 'small', onclick: () => fn().catch(e => toast(friendly(e), 'err')) }, label);
  const rename = async () => {
    const title = await promptBox('Rename album', 'Album name', a.title, 'Save');
    if (!title || title === a.title) return;
    await api('PATCH', url, { title });
    route();
  };
  const erase = async () => {
    if (!await confirmBox('Delete album?', 'Delete “' + a.title + '”? Its photos and videos stay in your library.', 'Delete album', true)) return;
    await api('DELETE', url);
    nav('albums');
  };
  const count = h('span', { class: 'hint' });
  page.replaceChildren(h('a', { href: '#/albums' }, '← Albums'),
    pageHead(a.title, count, a.count ? h('button', { class: 'small', onclick: sel.toggle }, 'Select') : null,
      a.imported ? null : [
        a.rule ? h('button', { class: 'small', onclick: () => automaticAlbumDialog(a) }, 'Edit rule') : [
          h('button', { class: 'small', onclick: () => nav('photos', { album: id }) }, 'Add photos'), action('Rename', rename)], action('Delete album', erase)]),
    a.rule ? h('p', { class: 'rule-note' }, glyph('auto'), a.rule.kind === 'date'
      ? 'Date range · ' + [a.rule.from || 'Beginning', a.rule.through || 'No end date'].join(' – ')
      : (a.rule.kind === 'place' ? 'Place' : a.rule.kind === 'person' ? 'Person' : 'Tag') + ' · ' + a.rule.value) : null,
    holder, grid, more);
  function append(result) {
    const from = items.length;
    items.push(...result.items);
    grid.append(...photoTiles(items, from));
    sel.paint();
    const total = result.album.count;
    count.textContent = total.toLocaleString() + (total === 1 ? ' picture' : ' pictures');
    if (!total) grid.replaceChildren(pageEmpty(a.rule ? 'auto' : 'albums', a.rule ? 'No pictures currently match this rule.' : 'No pictures in this album.'));
    more.replaceChildren();
    if (items.length < total && result.items.length) {
      const button = action('Show more', async () => {
        button.disabled = true;
        try { append(await api('GET', url + '?limit=200&offset=' + items.length)); }
        finally { button.disabled = false; }
      });
      more.append(button);
    }
  }
  append(first);
}

async function setPhotoState(ids, field, value) {
  await api('PATCH', '/photo-state', { ids, [field]: value });
  window.dispatchEvent(new Event('hb-photo-state'));
}

function photoStateButtons(id, field, on, changed) {
  const favorite = field === 'favorite';
  const toolbar = h('button', { type: 'button', class: favorite ? 'pv-btn star-button' : 'pv-btn', onclick: toggle });
  const details = favorite ? null : h('button', { type: 'button', class: 'small', onclick: toggle });
  async function toggle() {
    toolbar.disabled = true;
    if (details) details.disabled = true;
    try {
      await setPhotoState([id], field, !on);
      on = !on;
      changed?.(on);
      paint();
      toast(favorite ? (on ? 'Added to Favorites' : 'Removed from Favorites') : (on ? 'Moved to Archive' : 'Restored to timeline'));
    } catch (e) { toast(friendly(e), 'err'); }
    finally {
      toolbar.disabled = false;
      if (details) details.disabled = false;
    }
  }
  function paint() {
    const label = favorite ? (on ? 'Remove from Favorites' : 'Add to Favorites') : (on ? 'Restore to timeline' : 'Move to Archive');
    toolbar.title = label;
    toolbar.setAttribute('aria-label', label);
    if (favorite) {
      toolbar.setAttribute('aria-pressed', String(on));
      toolbar.replaceChildren(glyph('star'));
    } else {
      toolbar.replaceChildren(glyph('archive'), on ? ' Restore' : ' Archive');
      details.replaceChildren(glyph('archive'), ' ' + label);
    }
  }
  paint();
  return { toolbar, details };
}

// ---------- selecting and sharing ----------
// Turns the tiles inside container into things to pick: while selecting, a
// click picks a tile instead of opening it. The bar goes at the top of host.
function selectionFor(container, host, suggestTitle, { target, remove, collection } = {}) {
  const picked = new Map();
  let on = false;
  const count = h('b');
  const share = h('button', { class: 'primary small', onclick: () => shareDialog([...picked.values()], suggestTitle && suggestTitle()) }, 'Share…');
  const add = h('button', { class: 'small', onclick: async () => {
    const ids = [...picked.keys()];
    try {
      if (target) {
        await api('PATCH', '/albums/' + encodeURIComponent(target), { add: ids });
        nav('albums', { id: target });
      } else {
        await chooseAlbum(ids);
      }
    } catch (e) { toast(friendly(e), 'err'); }
  } }, target ? 'Add to this album' : 'Add to album…');
  const drop = remove ? h('button', { class: 'small', onclick: () => remove([...picked.keys()]).catch(e => toast(friendly(e), 'err')) }, 'Remove from album') : null;
  const organize = (field, value, label) => h('button', { class: 'small', onclick: async e => {
    const button = e.currentTarget;
    button.disabled = true;
    try { await setPhotoState([...picked.keys()], field, value); }
    catch (err) { toast(friendly(err), 'err'); }
    finally { button.disabled = !picked.size; }
  } }, label);
  const edits = collection && !target ? [
    organize('favorite', collection !== 'favorites', collection === 'favorites' ? 'Remove from Favorites' : 'Add to Favorites'),
    organize('archived', collection !== 'archive', collection === 'archive' ? 'Restore to timeline' : 'Move to Archive'),
  ] : [];
  const bar = h('div', { class: 'selectbar hidden' }, count, h('span', { class: 'hint' }, 'Click pictures to pick them.'), h('span', { class: 'grow' }),
    edits, add, drop, share, h('button', { class: 'small', onclick: () => { picked.clear(); paint(); } }, 'Clear'), h('button', { class: 'small', onclick: () => set(false) }, 'Done'));
  host.prepend(bar);
  function paint() {
    count.textContent = picked.size + ' selected';
    share.disabled = picked.size === 0;
    add.disabled = !picked.size || [...picked.values()].some(f => f.name && !f.media);
    if (drop) drop.disabled = !picked.size;
    edits.forEach(button => { button.disabled = !picked.size; });
    container.querySelectorAll('.tile').forEach(t => t.classList.toggle('selected', !!t._file && picked.has(t._file.id)));
  }
  function set(v) {
    on = v;
    if (!on) picked.clear();
    bar.classList.toggle('hidden', !on);
    container.classList.toggle('selecting-on', on);
    paint();
  }
  container.addEventListener('click', e => {
    if (!on || e.target.closest('.stack-badge')) return;
    const t = e.target.closest('.tile');
    if (!t || !t._file || t._file.isDir) return;
    e.stopPropagation();
    e.preventDefault();
    if (picked.has(t._file.id)) picked.delete(t._file.id); else picked.set(t._file.id, t._file);
    paint();
  }, true);
  return { toggle: () => set(!on), paint, forget: id => picked.delete(id) };
}

function copyButton(text, label = 'Copy link') {
  const b = h('button', { class: 'small', onclick: async () => {
    try { await navigator.clipboard.writeText(text); b.textContent = 'Copied'; setTimeout(() => { b.textContent = label; }, 1500); }
    catch { toast('Select the link and copy it by hand.', 'err'); }
  } }, label);
  return b;
}

function shareLimits(sh) {
  const out = [];
  if (sh.revokedAt) out.push('turned off');
  else if (sh.expiresAt) out.push((new Date(sh.expiresAt) < new Date() ? 'expired ' : 'until ') + fmtDate(sh.expiresAt));
  else out.push('no end date');
  if (sh.hasPin) out.push('PIN');
  if (sh.emails.length) out.push(sh.emails.length === 1 ? sh.emails[0] + ' only' : sh.emails.length + ' invited addresses');
  out.push(sh.allowDownload ? 'downloads allowed' : 'view only');
  return out.join(' · ');
}

// Makes a share link for the given files.
async function shareDialog(files, suggested) {
  if (!files.length) return;
  let emailLimit = false;
  try { emailLimit = !!(await api('GET', '/shares')).emailLimit; } catch (e) { if (e.status === 404) { toast('This server is too old for sharing. Update homebackupd.', 'err'); return; } }
  const title = h('input', { value: suggested || 'Shared photos', maxlength: 200 });
  const expiry = h('select', null, [['168', 'In 7 days'], ['24', 'In 1 day'], ['720', 'In 30 days'], ['0', 'Never']].map(([v, t]) => h('option', { value: v }, t)));
  const pin = h('input', { placeholder: 'No PIN', autocomplete: 'off', maxlength: 32 });
  const emails = h('input', { placeholder: emailLimit ? 'ann@example.com, bob@example.com' : 'Not available', disabled: !emailLimit });
  const dl = h('input', { type: 'checkbox' });
  const err = h('div', { class: 'error hidden' });
  const create = h('button', { type: 'submit', class: 'primary' }, 'Create link');
  const form = h('form', { onsubmit: async e => {
    e.preventDefault();
    err.classList.add('hidden');
    create.disabled = true;
    try {
      const sh = await api('POST', '/shares', {
        title: title.value, fileIds: files.map(f => f.id), expiresInHours: Number(expiry.value), pin: pin.value.trim(),
        emails: emails.value.split(/[\s,;]+/).filter(Boolean), allowDownload: dl.checked,
      });
      openModal(h('div', null,
        h('h2', null, 'Link created'),
        h('p', null, 'Anyone you send this to can look at ' + (sh.items === 1 ? 'this picture' : 'these ' + sh.items + ' pictures') + ', and nothing else on the server.'),
        h('div', { class: 'linkbox' }, h('span', { class: 'mono' }, sh.url), copyButton(sh.url)),
        h('p', { class: 'hint' }, shareLimits(sh) + (sh.hasPin ? '. Send the PIN separately.' : '.')),
        /^https?:\/\/[^/]*(\.local|localhost|\d+\.\d+\.\d+\.\d+)[:/]/.test(sh.url) ? h('p', { class: 'notice' }, 'This address only works on your home network. To share with people elsewhere, set "sharing.publicURL" on the server (see the README).') : null,
        h('div', { class: 'modal-actions' }, h('button', { onclick: () => { closeModal(); nav('shared'); } }, 'All shared links'), h('button', { class: 'primary', onclick: closeModal }, 'Done'))));
    } catch (ex) {
      err.textContent = friendly(ex);
      err.classList.remove('hidden');
    } finally {
      create.disabled = false;
    }
  } },
    h('h2', null, 'Share ' + (files.length === 1 ? '1 picture' : files.length + ' pictures')),
    h('p', { class: 'hint' }, 'Creates a short link to a view-only album of exactly these pictures.'),
    h('div', { class: 'field' }, h('label', null, 'Title'), title),
    h('div', { class: 'field' }, h('label', null, 'Link stops working'), expiry),
    h('div', { class: 'field' }, h('label', null, 'PIN (optional)'), pin, h('div', { class: 'hint' }, 'Viewers must type it. 4 characters or more.')),
    h('div', { class: 'field' }, h('label', null, 'Only these e-mail addresses (optional)'), emails,
      h('div', { class: 'hint' }, emailLimit ? 'Viewers sign in with a code sent to their address. Leave empty for anyone with the link.' : 'Needs Cloudflare Access in front of the server (see the README).')),
    h('label', { class: 'row field' }, dl, 'Let viewers download the originals'),
    err,
    h('div', { class: 'modal-actions' }, h('button', { type: 'button', onclick: closeModal }, 'Cancel'), create));
  openModal(form);
  setTimeout(() => title.select(), 0);
}

async function renderShared(params, main) {
  const draw = async () => {
    let r;
    try { r = await api('GET', '/shares'); }
    catch (e) {
      if (e.status !== 404) throw e;
      main.replaceChildren(pageHead('Shared'), pageEmpty('shared', 'This server is too old for sharing. Update homebackupd.'));
      return;
    }
    const shares = r.shares || [];
    main.replaceChildren(
      pageHead('Shared'),
      h('p', { class: 'hint' }, 'Links to view-only albums. To make one, search or open a folder, choose Select, pick pictures, then Share.'),
      h('div', { class: 'card' }, shares.length === 0 ? pageEmpty('shared', 'Nothing is shared.') :
        h('table', null,
          h('thead', null, h('tr', null, h('th', null, 'Album'), h('th', { class: 'num' }, 'Pictures'), h('th', null, 'Limits'), h('th', { class: 'num' }, 'Views'), h('th', null))),
          h('tbody', null, shares.map(sh => h('tr', null,
            h('td', null, h('div', null, h('b', null, sh.title), ' ', sh.open ? h('span', { class: 'badge ok' }, 'On') : h('span', { class: 'badge' }, 'Off')),
              h('div', { class: 'hint mono' }, sh.url), h('div', { class: 'hint' }, 'Made ' + fmtAgo(sh.created))),
            h('td', { class: 'num' }, sh.items.toLocaleString()),
            h('td', { class: 'small' }, shareLimits(sh)),
            h('td', { class: 'num', title: sh.lastView ? 'Last opened ' + fmtDate(sh.lastView) : '' }, sh.views.toLocaleString()),
            h('td', { class: 'actions' },
              sh.open ? copyButton(sh.url) : null,
              h('button', { class: 'small', onclick: () => shareViews(sh) }, 'Who looked'),
              sh.open ? h('button', { class: 'small danger', onclick: async () => {
                if (!await confirmBox('Turn off this link?', 'Nobody can open "' + sh.title + '" with it anymore. This cannot be undone; make a new link to share again.', 'Turn off', true)) return;
                try { await api('DELETE', '/shares/' + encodeURIComponent(sh.id)); toast('Link turned off'); draw(); }
                catch (e) { toast(friendly(e), 'err'); }
              } }, 'Turn off') : null)))))));
  };
  await draw();
}

async function shareViews(sh) {
  let r;
  try { r = await api('GET', '/shares/' + encodeURIComponent(sh.id)); }
  catch (e) { toast(friendly(e), 'err'); return; }
  const views = r.views || [];
  openModal(h('div', null,
    h('h2', null, 'Who looked at "' + sh.title + '"'),
    views.length === 0 ? h('p', { class: 'muted' }, 'Nobody has opened this link yet.') :
      h('table', null,
        h('thead', null, h('tr', null, h('th', null, 'When'), h('th', null, 'Who'), h('th', null, 'From'))),
        h('tbody', null, views.map(v => h('tr', null,
          h('td', { title: fmtDate(v.at) }, fmtAgo(v.at)),
          h('td', null, v.email || h('span', { class: 'muted' }, 'not signed in')),
          h('td', { class: 'mono small' }, v.addr || ''))))),
    h('p', { class: 'hint', style: 'margin-top:10px' }, 'The last 100 openings. An e-mail address is known when the viewer came through Cloudflare Access.'),
    h('div', { class: 'modal-actions' }, h('button', { onclick: closeModal }, 'Close'))), { wide: true });
}

// ---------- explore ----------
const CATEGORY_NAMES = { people: 'People', places: 'Places', nature: 'Nature', food: 'Food & drink', animals: 'Animals', activities: 'Activities & events', things: 'Things', documents: 'Documents & screens' };
const KIND_NAMES = { screenshot: 'Screenshots', document: 'Documents' };

// Places words on a spiral from the middle outwards, biggest first, each at
// the first spot where it overlaps nothing. Returns the words that fit.
function layoutCloud(words, W, H, measure) {
  const placed = [];
  const pad = 5, STEPS = 4000;
  for (const w of words) {
    const tw = measure(w.text, w.size), th = w.size;
    // An ellipse the shape of the box: r grows with the square root of the
    // step, so the steps cover the area evenly.
    for (let t = 0; t < STEPS; t++) {
      const a = 0.35 * t, r = (H / 2) * Math.sqrt(t / STEPS);
      const x = W / 2 + r * (W / H) * Math.cos(a) - tw / 2, y = H / 2 + r * Math.sin(a) - th / 2;
      if (x < 6 || y < 6 || x + tw > W - 6 || y + th > H - 6) continue;
      if (placed.some(p => x < p.x + p.w + pad && x + tw + pad > p.x && y < p.y + p.h + pad && y + th + pad > p.y)) continue;
      placed.push({ ...w, x, y, w: tw, h: th });
      break;
    }
  }
  return placed;
}

function wordCloud(words, width) {
  const W = Math.max(280, Math.floor(width)), H = W < 560 ? 360 : Math.min(460, Math.round(W * 0.42));
  const box = h('div', { class: 'cloud', style: 'height:' + H + 'px' });
  if (!words.length) return box;
  const max = words[0].count, min = words[words.length - 1].count;
  const big = W < 560 ? 40 : 58, small = W < 560 ? 12 : 13;
  // Size by the square root of the count, so a word's area tracks how common it is.
  const scale = c => small + (big - small) * (max === min ? 1 : (Math.sqrt(c) - Math.sqrt(min)) / (Math.sqrt(max) - Math.sqrt(min)));
  const ctx = document.createElement('canvas').getContext('2d');
  const font = getComputedStyle(document.body).fontFamily;
  const measure = (text, size) => { ctx.font = '600 ' + size + 'px ' + font; return ctx.measureText(text).width; };
  const placed = layoutCloud(words.map((w, i) => ({ text: w.tag, count: w.count, size: Math.round(scale(w.count)), i })), W, H, measure);
  for (const p of placed) {
    box.append(h('a', {
      style: 'left:' + p.x.toFixed(1) + 'px;top:' + p.y.toFixed(1) + 'px;font-size:' + p.size + 'px;color:var(--cloud-' + (p.i % 5 + 1) + ')',
      title: p.count.toLocaleString() + ' pictures',
      onclick: () => nav('search', { tag: p.text }),
    }, p.text));
  }
  return box;
}

async function renderExplore(params, main) {
  main.replaceChildren(pageHead('Explore'), h('p', { class: 'muted' }, 'Loading…'));
  let r;
  const places = api('GET', '/places?limit=120').catch(() => null);
  try { r = await api('GET', '/search/explore'); }
  catch (e) {
    if (e.status !== 404) throw e;
    main.replaceChildren(pageHead('Explore'), pageEmpty('explore', e.code === 'not_enabled'
      ? 'Explore needs photo search. Add a "search" section to homebackup.json on the server (see the README), then restart homebackupd.'
      : 'This server is too old for Explore. Update homebackupd.'));
    return;
  }
  if (!r.indexed) {
    main.replaceChildren(pageHead('Explore'), pageEmpty('explore', 'Nothing is described yet. The server works through your photos in the background; come back in a while.'));
    return;
  }
  const tile = (label, count, cover, onclick) => {
    const img = cover ? h('img', { alt: label, loading: 'lazy' }) : null;
    if (img) lazyThumb(img, cover.id, 'small');
    return h('a', { class: 'explore-tile', onclick }, img, h('div', { class: 'label' }, label, h('small', null, count.toLocaleString())));
  };
  const head = pageHead('Explore', h('span', { class: 'hint' }, r.indexed.toLocaleString() + ' photos and videos described'));
  const cloudSlot = h('div');
  const groups = (r.groups || []).map(g => h('div', { class: 'explore-group' },
    h('h3', null, CATEGORY_NAMES[g.category] || g.category),
    h('div', { class: 'explore-row' }, g.tags.map(t => tile(t.tag, t.count, t.cover, () => nav('search', { tag: t.tag }))))));
  const kinds = (r.kinds || []).length ? h('div', { class: 'explore-group' },
    h('h3', null, 'Types'),
    h('div', { class: 'explore-row' }, r.kinds.map(k => tile(KIND_NAMES[k.kind] || k.kind, k.count, k.cover, () => nav('search', { kind: k.kind }))))) : null;
  main.replaceChildren(head, cloudSlot, placesSection(await places), ...groups, kinds,
    groups.length ? null : h('p', { class: 'hint' }, 'Groups such as People, Places, and Food appear here once the server has sorted the tags.'));
  // The cloud is laid out for the width it gets, and again when that changes.
  let lastW = 0;
  const draw = () => {
    const w = cloudSlot.clientWidth;
    if (!w || Math.abs(w - lastW) < 40) return;
    lastW = w;
    cloudSlot.replaceChildren(wordCloud(r.words || [], w));
  };
  draw();
  const onResize = () => { if (cloudSlot.isConnected) draw(); else window.removeEventListener('resize', onResize); };
  window.addEventListener('resize', onResize);
}

// ---------- places and the map ----------
// A tile for one picture of the library, as the timeline and the place
// pages show it: the placeholder first, then the thumbnail.
function baseTile(it) {
  const img = h('img', { alt: '', loading: 'lazy', decoding: 'async' });
  const t = h('div', { class: 'tile tl-tile' }, img);
  if (it.ph) { const u = placeholderURL(it.ph); if (u) t.style.backgroundImage = 'url(' + u + ')'; }
  if (mediaCookie) {
    img.addEventListener('load', () => img.classList.add('in'), { once: true });
    img.addEventListener('error', () => img.remove(), { once: true });
    img.src = thumbURL(it.id, 'small');
  } else {
    img.classList.add('in');
    lazyThumb(img, it.id, 'small');
  }
  if (it.favorite) t.append(h('span', { class: 'tl-star', title: 'Favorite', 'aria-label': 'Favorite' }, glyph('star')));
  if (it.video) t.append(h('span', { class: 'tl-kind' }, '▶ ' + (it.dur ? fmtDuration(it.dur) : '')));
  const d = wallDate(it.t);
  if (d) t.title = d.toLocaleString(undefined, { dateStyle: 'full', timeStyle: 'short' });
  t._file = { id: it.id };
  return t;
}

// A sequence for the viewer over a list of such pictures.
function itemSeq(items, i) {
  return {
    get item() { const it = items[i]; return { id: it.id, video: it.video }; },
    async step(dir) { if (i + dir < 0 || i + dir >= items.length) return false; i += dir; return true; },
    get position() { return items.length > 1 ? (i + 1) + ' of ' + items.length : ''; },
  };
}

// The tiles of items[from...]; a click opens the viewer on the whole list.
function photoTiles(items, from = 0) {
  return items.slice(from).map((it, k) => {
    const i = from + k;
    const t = baseTile(it);
    if (it.stack) {
      t.append(h('button', { class: 'stack-badge', title: 'Show the ' + (it.stack.count - 1) + ' similar ' + (it.stack.count === 2 ? 'picture' : 'pictures'),
        onclick: e => { e.stopPropagation(); openViewer(itemSeq(items, i), { stack: it.stack.id }); } }, '+' + (it.stack.count - 1)));
    }
    t.addEventListener('click', () => openViewer(itemSeq(items, i)));
    return t;
  });
}

function dateSpan(first, last) {
  const a = wallDate(first), b = wallDate(last);
  if (!a || !b) return '';
  const f = d => d.toLocaleDateString(undefined, { month: 'short', year: 'numeric' });
  return f(a) === f(b) ? f(a) : f(a) + ' – ' + f(b);
}

// #/place?key=JP.40/kyoto shows the pictures taken in a town, region, or
// country; #/place?cluster=...&at=lat,lon&title=... those of a cluster of
// the map.
async function renderPlace(params, main) {
  const key = params.get('key'), cluster = params.get('cluster'), bbox = params.get('bbox');
  const at = (params.get('at') || '').split(',').map(Number);
  const items = [];
  const title = h('h1', null, params.get('title') || 'Place');
  const info = h('span', { class: 'hint' });
  const grid = h('div', { class: 'tl-grid pg' });
  const more = h('div', { class: 'more-row' });
  const holder = h('div');
  const actions = h('div', { class: 'row' });
  const sel = selectionFor(grid, holder, () => title.textContent);
  main.replaceChildren(h('div', { class: 'page-head' }, title, actions), holder, grid, more);
  const load = async () => {
    more.replaceChildren(h('span', { class: 'muted' }, 'Loading…'));
    const r = await api('GET', '/places/photos?limit=300&offset=' + items.length + (key ? '&place=' + encodeURIComponent(key) : cluster ? '&cluster=' + encodeURIComponent(cluster) : '&bbox=' + encodeURIComponent(bbox || '')));
    const from = items.length;
    items.push(...(r.items || []));
    grid.append(...photoTiles(items, from));
    sel.paint();
    const p = r.place;
    if (p) title.textContent = p.label;
    const span = p ? dateSpan(p.first, p.last) : (items.length ? dateSpan(items[items.length - 1].t, items[0].t) : '');
    info.textContent = r.total.toLocaleString() + (r.total === 1 ? ' picture' : ' pictures') + (span ? ' · ' + span : '');
    let onMap = null;
    if (p && p.lat != null) onMap = { lat: p.lat, lon: p.lon, z: 11 };
    else if (at.length === 2 && isFinite(at[0]) && isFinite(at[1])) onMap = { lat: at[0], lon: at[1], z: 12 };
    actions.replaceChildren(info,
      h('button', { class: 'small', onclick: sel.toggle }, 'Select'),
      onMap ? h('button', { class: 'small', onclick: () => nav('map', onMap) }, 'Show on map') : h('a', { class: 'small', href: '#/map' }, 'Map'),
      h('a', { href: '#/explore', class: 'small' }, '← Explore'));
    more.replaceChildren(items.length < r.total ? h('button', { onclick: () => load().catch(e => toast(friendly(e), 'err')) }, 'Show more (' + (r.total - items.length).toLocaleString() + ' left)') : '');
    if (!r.total) grid.replaceChildren(h('div', { class: 'empty' }, 'No pictures here.'));
  };
  await load();
}

// How many pictures have a place, and how many of those by a guess.
function placedNote(pl) {
  const guessed = (pl.fromNearby || 0) + (pl.fromModel || 0);
  return pl.located.toLocaleString() + ' of ' + pl.pictures.toLocaleString() + ' pictures have a place' +
    (guessed ? ', ' + guessed.toLocaleString() + ' of them by a guess' : '');
}

// The Places part of the Explore page.
function placesSection(pl) {
  if (!pl || !pl.located) return null;
  const tile = g => {
    const img = g.cover ? h('img', { alt: g.label, loading: 'lazy' }) : null;
    const el = h('a', { class: 'explore-tile', title: g.label, onclick: () => nav('place', { key: g.key }) }, img,
      h('div', { class: 'label' }, g.name, h('small', null, g.count.toLocaleString())));
    if (img) lazyThumb(img, g.cover, 'small');
    if (g.ph) { const u = placeholderURL(g.ph); if (u) { el.style.backgroundImage = 'url(' + u + ')'; el.style.backgroundSize = 'cover'; } }
    return el;
  };
  const row = h('div', { class: 'explore-row' });
  const towns = pl.towns || [];
  let shown = 0;
  const moreBtn = h('button', { class: 'small', onclick: () => grow(48) }, 'More places');
  const grow = n => {
    row.append(...towns.slice(shown, shown + n).map(tile));
    shown = Math.min(towns.length, shown + n);
    moreBtn.classList.toggle('hidden', shown >= towns.length);
  };
  grow(12);
  const chips = list => h('div', { class: 'tagchips', style: 'margin-top:10px' },
    list.map(g => h('button', { onclick: () => nav('place', { key: g.key }) }, g.name, h('span', { class: 'n' }, g.count.toLocaleString()))));
  return h('div', { class: 'explore-group' },
    h('h3', null, 'Places ', h('a', { href: '#/map', style: 'text-transform:none;letter-spacing:0;font-weight:500;margin-left:8px' }, 'Open the map →')),
    row,
    h('div', { class: 'row', style: 'margin-top:10px' }, moreBtn,
      h('span', { class: 'hint' }, placedNote(pl) + '.')),
    (pl.countries || []).length > 1 ? chips(pl.countries) : null,
    (pl.regions || []).length > 1 ? chips(pl.regions.slice(0, 30)) : null);
}

// The map. Positions are on a square map of the world (Web Mercator) with
// x and y from 0 to 1; at zoom z that square is 256 * 2^z points wide.
const mercX = lon => (lon + 180) / 360;
const mercY = lat => {
  const s = Math.sin(Math.max(-85.0511, Math.min(85.0511, lat)) * Math.PI / 180);
  return 0.5 - Math.log((1 + s) / (1 - s)) / (4 * Math.PI);
};
const unmercY = y => Math.atan(Math.sinh(Math.PI * (1 - 2 * y))) * 180 / Math.PI;
const wrapLon = lon => ((lon + 180) % 360 + 360) % 360 - 180;

// The outlines of countries, state borders, and lakes that the server
// carries, turned into map positions once.
let worldShapes = null;
function loadWorld() {
  if (!worldShapes) {
    worldShapes = api('GET', '/map/world').then(w => {
      const k = 1 / w.scale;
      const ring = r => {
        const out = new Float64Array(r.length);
        let x = 0, y = 0;
        for (let i = 0; i + 1 < r.length; i += 2) { x += r[i]; y += r[i + 1]; out[i] = mercX(x * k); out[i + 1] = mercY(y * k); }
        return out;
      };
      return {
        land: w.land.map(l => ({ name: l.n, zoom: l.z || 0, lx: mercX(l.l[0]), ly: mercY(l.l[1]), x0: mercX(l.b[0]), x1: mercX(l.b[2]), y0: mercY(l.b[3]), y1: mercY(l.b[1]), code: l.c || '', rings: l.r.map(ring) })),
        lines: w.lines.map(ring), lakes: w.lakes.map(ring),
      };
    });
    worldShapes.catch(() => { worldShapes = null; });
  }
  return worldShapes;
}

async function renderMap(params, main) {
  let pl;
  try { pl = await api('GET', '/places?limit=2000'); }
  catch (e) {
    if (e.status !== 404) throw e;
    main.replaceChildren(pageHead('Map'), pageEmpty('map', e.code === 'not_enabled'
      ? 'The map needs the photo index. Add a "search" section to homebackup.json on the server (see the README), then restart homebackupd.'
      : 'This server is too old for the map. Update homebackupd.'));
    return;
  }
  if (!pl.located) {
    main.replaceChildren(pageHead('Map'), pageEmpty('map', 'No picture says where it was taken yet. Photos from a phone usually do; the server reads that in the background.'));
    return;
  }
  const tiles = pl.tiles && pl.tiles.url ? pl.tiles : null;
  const canvas = h('canvas', { class: 'map-canvas', tabindex: '0', 'aria-label': 'Map of where your pictures were taken' });
  const pins = h('div', { class: 'map-pins' });
  const panel = h('aside', { class: 'map-panel hidden' });
  const credit = h('div', { class: 'map-credit' }, tiles ? (tiles.attribution || '') : 'Outlines: Natural Earth · Towns: GeoNames');
  // Two things to see on the map: the pictures, in clusters, or the places
  // they were taken in, as countries and towns that have been visited.
  let mode = params.get('show') === 'places' ? 'places' : 'photos';
  const visited = new Set((pl.countries || []).map(c => c.cc));
  const towns = (pl.towns || []).filter(t => t.lat != null).sort((a, b) => b.count - a.count);
  const note = h('span', { class: 'hint' });
  const modeBox = h('div', { class: 'map-mode', role: 'group', 'aria-label': 'What the map shows' });
  const paintMode = () => {
    modeBox.replaceChildren(['photos', 'places'].map(m => h('button', { class: m === mode ? 'on' : '', 'aria-pressed': String(m === mode), onclick: () => setMode(m) }, m === 'photos' ? 'Photos' : 'Places')));
    const n = (pl.countries || []).length, r = (pl.regions || []).length;
    note.textContent = mode === 'places'
      ? n.toLocaleString() + (n === 1 ? ' country' : ' countries') + ' · ' + r.toLocaleString() + (r === 1 ? ' region' : ' regions') + ' · ' + towns.length.toLocaleString() + (towns.length === 1 ? ' town' : ' towns')
      : placedNote(pl);
  };
  const wrap = h('div', { class: 'map-wrap' }, canvas, pins, modeBox,
    h('div', { class: 'map-zoom' },
      h('button', { 'aria-label': 'Zoom in', onclick: () => zoomAt(W / 2, H / 2, 1) }, '+'),
      h('button', { 'aria-label': 'Zoom out', onclick: () => zoomAt(W / 2, H / 2, -1) }, '−'),
      h('button', { 'aria-label': 'Show every place', title: 'Show every place', onclick: () => fitAll() }, '⤢')),
    credit, panel);
  main.replaceChildren(
    pageHead('Map', note),
    wrap);
  paintMode();

  const ctx = canvas.getContext('2d');
  let W = 0, H = 0, cx = 0.5, cy = 0.4, z = 1;
  let world = null, clusters = [], labels = [], focus = null;
  const size = () => 256 * Math.pow(2, z);
  const zMin = () => Math.max(0, Math.log2(Math.max(H, 1) / 256));
  const zMax = tiles ? 19 : 16;
  const sx = x => (x - cx) * size() + W / 2;
  const sy = y => (y - cy) * size() + H / 2;
  // The copy of a longitude's position that is nearest the middle of the view.
  const nearX = x => x + Math.round(cx - x);

  function clamp() {
    z = Math.min(zMax, Math.max(zMin(), z));
    const half = H / 2 / size();
    cy = half >= 0.5 ? 0.5 : Math.min(1 - half, Math.max(half, cy));
    cx = ((cx % 1) + 1) % 1;
  }

  let frame = 0;
  function redraw() { if (!frame) frame = requestAnimationFrame(() => { frame = 0; draw(); }); }

  const tileCache = new Map();
  function tileImage(zi, x, y) {
    const key = zi + '/' + x + '/' + y;
    let img = tileCache.get(key);
    if (!img) {
      img = new Image();
      img.onload = redraw;
      img.src = tiles.url.replace('{z}', zi).replace('{x}', x).replace('{y}', y);
      tileCache.set(key, img);
      if (tileCache.size > 400) tileCache.delete(tileCache.keys().next().value);
    }
    return img;
  }

  function draw() {
    const dpr = window.devicePixelRatio || 1;
    const r = wrap.getBoundingClientRect();
    if (!r.width || !r.height) return;
    if (r.width !== W || r.height !== H || canvas.width !== Math.round(r.width * dpr)) {
      W = r.width; H = r.height;
      canvas.width = Math.round(W * dpr); canvas.height = Math.round(H * dpr);
      clamp();
    }
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const css = getComputedStyle(wrap);
    const color = n => css.getPropertyValue(n).trim();
    ctx.fillStyle = color('--map-sea');
    ctx.fillRect(0, 0, W, H);
    const S = size();
    const k0 = Math.floor(cx - W / 2 / S), k1 = Math.floor(cx + W / 2 / S); // which copies of the world are in view
    // Names: a name is left out when it would cover another, or a pin.
    const taken = clusters.map(c => { const x = sx(nearX(mercX(c.lon))), y = sy(mercY(c.lat)); return [x - c.r - 4, y - c.r - 10, x + c.r + 10, y + c.r + 4]; });
    const write = (text, x, y, font, fill, dot) => {
      ctx.font = font;
      const w = ctx.measureText(text).width;
      const box = [x - w / 2 - 4, y - 9, x + w / 2 + 4, y + 9];
      if (box[2] < 0 || box[0] > W || box[3] < 0 || box[1] > H) return;
      if (taken.some(t => box[0] < t[2] && box[2] > t[0] && box[1] < t[3] && box[3] > t[1])) return;
      taken.push(box);
      ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
      ctx.lineWidth = 3; ctx.strokeStyle = color(tiles ? '--map-halo' : '--map-land'); ctx.strokeText(text, x, y);
      ctx.fillStyle = fill; ctx.fillText(text, x, y);
      if (dot) { ctx.beginPath(); ctx.arc(x, y + 11, 2, 0, 2 * Math.PI); ctx.fill(); }
    };
    if (tiles) {
      const zi = Math.max(0, Math.min(19, Math.round(z)));
      const n = Math.pow(2, zi), ts = S / n;
      const x0 = Math.floor((cx - W / 2 / S) * n), x1 = Math.floor((cx + W / 2 / S) * n);
      const y0 = Math.max(0, Math.floor((cy - H / 2 / S) * n)), y1 = Math.min(n - 1, Math.floor((cy + H / 2 / S) * n));
      for (let x = x0; x <= x1; x++) for (let y = y0; y <= y1; y++) {
        const img = tileImage(zi, ((x % n) + n) % n, y);
        if (img.complete && img.naturalWidth) ctx.drawImage(img, sx(x / n), sy(y / n), ts + 0.5, ts + 0.5);
      }
    } else if (world) {
      const trace = (ring, k) => {
        ctx.moveTo((ring[0] + k - cx) * S + W / 2, (ring[1] - cy) * S + H / 2);
        for (let i = 2; i < ring.length; i += 2) ctx.lineTo((ring[i] + k - cx) * S + W / 2, (ring[i + 1] - cy) * S + H / 2);
      };
      const y0 = cy - H / 2 / S, y1 = cy + H / 2 / S;
      ctx.beginPath();
      for (let k = k0; k <= k1; k++) {
        const v0 = cx - W / 2 / S - k, v1 = cx + W / 2 / S - k;
        for (const l of world.land) {
          if (l.x1 < v0 || l.x0 > v1 || l.y1 < y0 || l.y0 > y1) continue;
          for (const ring of l.rings) { trace(ring, k); ctx.closePath(); }
        }
      }
      ctx.fillStyle = color('--map-land');
      ctx.fill('evenodd');
      ctx.lineWidth = 1;
      ctx.lineJoin = 'round';
      ctx.strokeStyle = color('--map-border');
      ctx.stroke();
      if (mode === 'places') {
        // The countries there are pictures from.
        ctx.beginPath();
        for (let k = k0; k <= k1; k++) {
          const v0 = cx - W / 2 / S - k, v1 = cx + W / 2 / S - k;
          for (const l of world.land) {
            if (!visited.has(l.code) || l.x1 < v0 || l.x0 > v1 || l.y1 < y0 || l.y0 > y1) continue;
            for (const ring of l.rings) { trace(ring, k); ctx.closePath(); }
          }
        }
        ctx.fillStyle = color('--map-visited');
        ctx.fill('evenodd');
        ctx.stroke();
      }
      ctx.beginPath();
      for (let k = k0; k <= k1; k++) for (const ring of world.lakes) { trace(ring, k); ctx.closePath(); }
      ctx.fillStyle = color('--map-sea');
      ctx.fill();
      if (z >= 3) {
        ctx.beginPath();
        for (let k = k0; k <= k1; k++) for (const ring of world.lines) trace(ring, k);
        ctx.strokeStyle = color('--map-state');
        ctx.stroke();
      }
      if (mode === 'places') drawTowns(write);
      // Names: countries from afar, towns close up.
      if (z < 6.5) {
        for (let k = k0; k <= k1; k++) for (const l of world.land) {
          if (z + 1 < l.zoom) continue; // too small to name from this far
          write(l.name, (l.lx + k - cx) * S + W / 2, sy(l.ly), '600 11.5px ' + css.fontFamily, color('--map-name'), false);
        }
      }
      if (z >= 4.5) for (const t of labels) write(t.name, sx(nearX(mercX(t.lon))), sy(mercY(t.lat)) - 11, '12px ' + css.fontFamily, color('--map-town'), true);
    }
    if (mode === 'places' && (tiles || !world)) drawTowns(write);
    if (focus) {
      const x = sx(nearX(mercX(focus.lon))), y = sy(mercY(focus.lat));
      ctx.beginPath(); ctx.arc(x, y, 7, 0, 2 * Math.PI);
      ctx.fillStyle = '#e11d48'; ctx.fill();
      ctx.lineWidth = 2.5; ctx.strokeStyle = '#fff'; ctx.stroke();
    }
    for (const c of clusters) {
      c.el.style.transform = 'translate(' + (sx(nearX(mercX(c.lon))) - c.r).toFixed(1) + 'px,' + (sy(mercY(c.lat)) - c.r).toFixed(1) + 'px)';
    }
  }

  // The towns there are pictures from: a dot each, the larger the more
  // pictures, with the names of as many as there is room for.
  const townRadius = t => Math.max(4, Math.min(13, 3 + Math.sqrt(t.count) * 0.3 + Math.max(0, z - 3) * 0.6));
  const townAt = t => [sx(nearX(mercX(t.lon))), sy(mercY(t.lat))];
  function drawTowns(write) {
    const css = getComputedStyle(wrap);
    const dot = css.getPropertyValue('--map-dot').trim(), ring = css.getPropertyValue('--map-land').trim(), ink = css.getPropertyValue('--map-town').trim();
    const seen = [];
    for (let i = towns.length - 1; i >= 0; i--) { // the largest last, on top
      const t = towns[i], [x, y] = townAt(t), r = townRadius(t);
      if (x < -20 || x > W + 20 || y < -20 || y > H + 20) continue;
      ctx.beginPath(); ctx.arc(x, y, r, 0, 2 * Math.PI);
      ctx.fillStyle = dot; ctx.globalAlpha = hover === t ? 1 : 0.88; ctx.fill(); ctx.globalAlpha = 1;
      ctx.lineWidth = hover === t ? 3 : 2; ctx.strokeStyle = ring; ctx.stroke();
      seen.push([t, x, y, r]);
    }
    // Names for the towns with the most pictures first; from afar only a few.
    const most = z < 2.5 ? 8 : z < 4 ? 24 : 400;
    seen.reverse().slice(0, most).forEach(([t, x, y, r]) => write(t.name, x, y - r - 10, '600 12px ' + css.fontFamily, ink, false));
  }
  let hover = null;
  function townUnder(px, py) {
    let best = null, bd = Infinity;
    for (const t of towns) {
      const [x, y] = townAt(t), d = Math.hypot(x - px, y - py);
      if (d <= townRadius(t) + 5 && d < bd) { best = t; bd = d; }
    }
    return best;
  }
  function setMode(m) {
    if (m === mode) return;
    mode = m;
    hover = null;
    canvas.style.cursor = '';
    panel.classList.add('hidden');
    paintMode();
    moved();
  }

  // What is in view, in degrees; null for the longitudes when the whole
  // world is.
  function viewBox(pad) {
    const S = size(), hw = W / 2 / S * pad, hh = H / 2 / S * pad;
    const south = unmercY(Math.min(1, cy + hh)), north = unmercY(Math.max(0, cy - hh));
    if (hw >= 0.5) return [-180, south, 180, north];
    return [wrapLon((cx - hw) * 360 - 180), south, wrapLon((cx + hw) * 360 - 180), north];
  }

  let asked = 0, moveTimer = null;
  async function refresh() {
    if (!W) return;
    const mine = ++asked;
    if (mode === 'places') { clusters = []; labels = []; pins.replaceChildren(); redraw(); return; }
    const zi = Math.round(z);
    const box = viewBox(1.3).map(v => v.toFixed(5)).join(',');
    try {
      const [r, lb] = await Promise.all([
        api('GET', '/map?zoom=' + zi + '&bbox=' + box),
        !tiles && z >= 4.5 ? api('GET', '/map/labels?limit=40&bbox=' + viewBox(1).map(v => v.toFixed(4)).join(',')).catch(() => null) : null,
      ]);
      if (mine !== asked || !wrap.isConnected) return;
      labels = lb ? lb.places || [] : [];
      clusters = (r.clusters || []).map(c => {
        const d = c.count >= 100 ? 64 : c.count >= 10 ? 56 : 48;
        const img = h('img', { alt: '', draggable: 'false' });
        const el = h('button', { class: 'map-pin', style: 'width:' + d + 'px;height:' + d + 'px', title: (c.place ? c.place + ' · ' : '') + c.count.toLocaleString() + (c.count === 1 ? ' picture' : ' pictures'),
          onclick: () => openCluster(c) }, img, c.count > 1 ? h('b', null, c.count >= 10000 ? Math.round(c.count / 1000) + 'k' : c.count.toLocaleString()) : null);
        if (c.ph) { const u = placeholderURL(c.ph); if (u) el.style.backgroundImage = 'url(' + u + ')'; }
        if (mediaCookie) img.src = thumbURL(c.cover, 'small'); else loadThumb(img, c.cover, 'small');
        return { ...c, el, r: d / 2 };
      });
      pins.replaceChildren(...clusters.slice().reverse().map(c => c.el)); // the largest on top
      redraw();
    } catch (e) { if (e.status !== 401) toast(friendly(e), 'err'); }
  }
  function moved() {
    redraw();
    clearTimeout(moveTimer);
    moveTimer = setTimeout(() => {
      if (!wrap.isConnected) return;
      const lat = unmercY(cy).toFixed(4), lon = wrapLon(cx * 360 - 180).toFixed(4);
      try { history.replaceState(history.state, '', '#/map?lat=' + lat + '&lon=' + lon + '&z=' + z.toFixed(2) + (mode === 'places' ? '&show=places' : '')); } catch {}
      refresh();
    }, 180);
  }
  function zoomAt(px, py, dz) {
    const mx = cx + (px - W / 2) / size(), my = cy + (py - H / 2) / size();
    z = Math.min(zMax, Math.max(zMin(), z + dz));
    cx = mx - (px - W / 2) / size();
    cy = my - (py - H / 2) / size();
    clamp();
    moved();
  }
  function fitBox(w, s, e, n, most) {
    let x0 = mercX(w), x1 = mercX(e);
    if (x1 < x0) x1 += 1;
    const y0 = mercY(n), y1 = mercY(s);
    cx = (x0 + x1) / 2; cy = (y0 + y1) / 2;
    z = Math.min(most, Math.log2(Math.min((W - 120) / Math.max(x1 - x0, 1e-6), (H - 120) / Math.max(y1 - y0, 1e-6)) / 256));
    clamp();
    moved();
  }
  async function fitAll() {
    if (pl.bounds) { fitBox(...pl.bounds, 11); return; }
    const r = await api('GET', '/map?zoom=2');
    const cs = r.clusters || [];
    if (!cs.length) return;
    let w = 180, s = 90, e = -180, n = -90;
    for (const c of cs) { w = Math.min(w, c.box[0]); s = Math.min(s, c.box[1]); e = Math.max(e, c.box[2]); n = Math.max(n, c.box[3]); }
    fitBox(w, s, e, n, 11);
  }

  // A click on a cluster lists its pictures beside the map; a single
  // picture opens at once.
  function openCluster(c) {
    return openPanel('cluster=' + encodeURIComponent(c.key), { cluster: c.key, at: c.lat + ',' + c.lon, title: c.place || 'Pictures here' }, c.place);
  }
  async function openPanel(query, page, place) {
    const c = { place };
    const items = [];
    let r;
    try { r = await api('GET', '/places/photos?limit=300&' + query); }
    catch (e) { toast(friendly(e), 'err'); return; }
    items.push(...(r.items || []));
    if (!items.length) return;
    if (r.total === 1) { openViewer(itemSeq(items, 0)); return; }
    const grid = h('div', { class: 'tl-grid pg' }, photoTiles(items));
    const span = dateSpan(items[items.length - 1].t, items[0].t);
    const title = c.place || 'Pictures here';
    panel.replaceChildren(
      h('div', { class: 'map-panel-head' },
        h('div', null, h('b', null, title), h('div', { class: 'hint' }, r.total.toLocaleString() + ' pictures' + (span ? ' · ' + span : ''))),
        h('span', { class: 'grow' }),
        h('button', { class: 'small', title: 'Open these on a page of their own', onclick: () => nav('place', page) }, 'Open'),
        h('button', { class: 'small', 'aria-label': 'Close', onclick: () => panel.classList.add('hidden') }, '✕')),
      grid,
      r.total > items.length ? h('p', { class: 'hint', style: 'margin:10px 0 0' }, 'The newest ' + items.length + ' are shown. ', h('a', { href: '#', onclick: e => { e.preventDefault(); nav('place', page); } }, 'See all')) : null);
    panel.classList.remove('hidden');
    panel.scrollTop = 0;
  }

  // Dragging moves the map, two fingers or the wheel zoom it.
  const fingers = new Map();
  let pinch = 0;
  let dragged = 0;
  canvas.addEventListener('pointerdown', e => {
    canvas.setPointerCapture(e.pointerId);
    fingers.set(e.pointerId, { x: e.clientX, y: e.clientY });
    pinch = 0;
    dragged = 0;
  });
  canvas.addEventListener('pointermove', e => {
    const f = fingers.get(e.pointerId);
    const r = canvas.getBoundingClientRect();
    if (!f) {
      // Over a town: say which, and that it can be opened.
      if (mode !== 'places') return;
      const t = townUnder(e.clientX - r.left, e.clientY - r.top);
      if (t !== hover) {
        hover = t;
        canvas.style.cursor = t ? 'pointer' : '';
        canvas.title = t ? t.label + ' · ' + t.count.toLocaleString() + (t.count === 1 ? ' picture' : ' pictures') : '';
        redraw();
      }
      return;
    }
    dragged += Math.abs(e.clientX - f.x) + Math.abs(e.clientY - f.y);
    if (fingers.size === 1) {
      cx -= (e.clientX - f.x) / size();
      cy -= (e.clientY - f.y) / size();
      f.x = e.clientX; f.y = e.clientY;
      clamp();
      moved();
      return;
    }
    f.x = e.clientX; f.y = e.clientY;
    const [a, b] = [...fingers.values()];
    const d = Math.hypot(a.x - b.x, a.y - b.y);
    if (pinch && d) zoomAt((a.x + b.x) / 2 - r.left, (a.y + b.y) / 2 - r.top, Math.log2(d / pinch));
    pinch = d;
  });
  const lift = e => { fingers.delete(e.pointerId); pinch = 0; };
  canvas.addEventListener('pointerup', e => {
    const one = fingers.size === 1 && dragged < 6;
    lift(e);
    if (!one || mode !== 'places') return;
    const r = canvas.getBoundingClientRect();
    const t = townUnder(e.clientX - r.left, e.clientY - r.top);
    if (t) openPanel('place=' + encodeURIComponent(t.key), { key: t.key }, t.label);
  });
  canvas.addEventListener('pointercancel', lift);
  canvas.addEventListener('wheel', e => {
    e.preventDefault();
    const r = canvas.getBoundingClientRect();
    zoomAt(e.clientX - r.left, e.clientY - r.top, -e.deltaY * (e.deltaMode ? 0.05 : e.ctrlKey ? 0.01 : 0.0025));
  }, { passive: false });
  canvas.addEventListener('dblclick', e => {
    const r = canvas.getBoundingClientRect();
    zoomAt(e.clientX - r.left, e.clientY - r.top, e.shiftKey ? -1 : 1);
  });
  canvas.addEventListener('keydown', e => {
    const step = 80 / size();
    if (e.key === '+' || e.key === '=') zoomAt(W / 2, H / 2, 1);
    else if (e.key === '-') zoomAt(W / 2, H / 2, -1);
    else if (e.key === 'ArrowLeft') { cx -= step; clamp(); moved(); }
    else if (e.key === 'ArrowRight') { cx += step; clamp(); moved(); }
    else if (e.key === 'ArrowUp') { cy -= step; clamp(); moved(); }
    else if (e.key === 'ArrowDown') { cy += step; clamp(); moved(); }
    else return;
    e.preventDefault();
  });
  const onResize = () => { redraw(); clearTimeout(moveTimer); moveTimer = setTimeout(refresh, 180); };
  window.addEventListener('resize', onResize);
  window.addEventListener('hb-themechange', redraw);
  onLeave(() => { window.removeEventListener('resize', onResize); window.removeEventListener('hb-themechange', redraw); clearTimeout(moveTimer); });

  draw(); // measures the map
  const lat = parseFloat(params.get('lat')), lon = parseFloat(params.get('lon')), zz = parseFloat(params.get('z'));
  if (isFinite(lat) && isFinite(lon)) {
    cx = mercX(lon); cy = mercY(lat); z = isFinite(zz) ? zz : 10;
    if (params.get('pin')) focus = { lat, lon };
    clamp();
    redraw();
    refresh();
  } else {
    await fitAll();
  }
  if (!tiles) loadWorld().then(w => { world = w; redraw(); }).catch(e => { if (e.status !== 401) toast('The map outlines could not be loaded: ' + friendly(e), 'err'); });
}

// ---------- people ----------
// The picture of a face: a square cut out of the photo it is in.
function faceImg(ref, cls) {
  const img = h('img', { class: cls || 'face', alt: '', loading: 'lazy', decoding: 'async', draggable: 'false' });
  const path = '/files/' + encodeURIComponent(ref.file) + '/faces/' + encodeURIComponent(ref.face);
  if (mediaCookie) img.src = API + path;
  else api('GET', path, undefined, { raw: true }).then(r => r.blob()).then(b => { img.src = URL.createObjectURL(b); }).catch(() => {});
  return img;
}
const picturesText = n => n.toLocaleString() + (n === 1 ? ' picture' : ' pictures');

function personTile(p, onclick) {
  return h('button', { class: 'person' + (p.name ? '' : ' unnamed'), title: (p.name || 'Not named yet') + ' · ' + picturesText(p.pictures), onclick: onclick || (() => nav('person', { id: p.id })) },
    p.cover ? faceImg(p.cover) : h('span', { class: 'face' }),
    h('b', null, p.name || 'Who is this?'),
    h('small', null, picturesText(p.pictures)));
}

// A name field that offers the names given so far.
function nameField(names, value) {
  const list = h('datalist', { id: 'names-' + Math.random().toString(36).slice(2) }, names.map(n => h('option', { value: n })));
  const input = h('input', { type: 'text', value: value || '', placeholder: 'Name', autocomplete: 'off', list: list.id, maxlength: '80', 'aria-label': 'Name' });
  return { input, list };
}

async function renderPeople(params, main) {
  let r;
  try { r = await api('GET', '/people' + (params.get('hidden') ? '?hidden=1' : '')); }
  catch (e) {
    if (e.status !== 404) throw e;
    main.replaceChildren(pageHead('People'), pageEmpty('people', e.code === 'not_enabled'
      ? 'People need the photo index. Add a "search" section to homebackup.json on the server (see the README), then restart homebackupd.'
      : 'This server is too old for people. Update homebackupd.'));
    return;
  }
  const people = r.people || [];
  if (!people.length) {
    main.replaceChildren(pageHead('People'), pageEmpty('people',
      !r.enabled && !r.faces ? 'The server groups the faces in your pictures into people once a face service is set up: see "People" in the README, add "faces" to the "search" section of homebackup.json, and restart homebackupd.'
        : r.left ? 'Looking for faces: ' + r.left.toLocaleString() + ' pictures to go. People appear here as they are found.'
        : 'No people found in your pictures yet.'));
    if (r.left) { liveTimer = setInterval(() => { if (!viewer && !document.querySelector('.modal')) route(); }, 15000); }
    return;
  }
  const showHidden = !!params.get('hidden');
  const named = people.filter(p => p.name && (showHidden || !p.hidden));
  const unnamed = people.filter(p => !p.name && !p.hidden);
  const hiddenOnes = showHidden ? people.filter(p => p.hidden) : [];
  const names = named.map(p => p.name);
  const BIG = 5; // an unnamed person in fewer pictures is likely a passer-by
  const ask = unnamed.filter(p => p.pictures >= BIG);
  const rest = unnamed.filter(p => p.pictures < BIG);

  // "Who is this?": one unnamed person at a time, the one in the most
  // pictures first.
  const askBox = h('div');
  let at = 0;
  const skipped = new Set();
  async function showAsk() {
    while (at < ask.length && skipped.has(ask[at].id)) at++;
    if (showHidden || at >= ask.length) { askBox.replaceChildren(); return; }
    const p = ask[at];
    const { input, list } = nameField(names);
    const more = h('div', { class: 'ask-faces' });
    const next = () => { skipped.add(p.id); at++; showAsk(); };
    const save = async e => {
      e.preventDefault();
      const name = input.value.trim();
      if (!name) { input.focus(); return; }
      try {
        await api('PATCH', '/people/' + p.id, { name });
        toast(names.some(n => n.toLowerCase() === name.toLowerCase()) ? 'Added to ' + name : 'Named ' + name, 'ok');
        route();
      } catch (err) { toast(friendly(err), 'err'); }
    };
    askBox.replaceChildren(h('form', { class: 'card ask', onsubmit: save },
      h('div', { class: 'ask-face' }, p.cover ? faceImg(p.cover, 'face big') : null),
      h('div', { class: 'ask-body' },
        h('h2', null, 'Who is this?'),
        h('p', { class: 'hint' }, 'In ' + picturesText(p.pictures) + (dateSpan(p.first, p.last) ? ', ' + dateSpan(p.first, p.last) : '') + '. ' +
          (ask.length - at > 1 ? (ask.length - at - 1).toLocaleString() + ' more to name after this one.' : 'The last one to name.')),
        more,
        h('div', { class: 'row' }, input, list,
          h('button', { type: 'submit', class: 'primary' }, 'Save'),
          h('button', { type: 'button', onclick: next }, 'Skip'),
          h('button', { type: 'button', title: 'Do not show this person among the people', onclick: async () => {
            try { await api('PATCH', '/people/' + p.id, { hidden: true }); p.hidden = true; next(); toast('Hidden. "Show hidden" below brings them back.', 'ok'); }
            catch (err) { toast(friendly(err), 'err'); }
          } }, 'Nobody I know'),
          h('a', { href: '#/person?id=' + p.id, class: 'small' }, 'See the pictures')))));
    try {
      const f = await api('GET', '/people/' + p.id + '/faces?order=best&limit=7');
      if (ask[at] === p) more.replaceChildren((f.faces || []).filter(x => !p.cover || x.id !== p.cover.face).slice(0, 6).map(x => faceImg({ file: x.file, face: x.id })));
    } catch {}
    if (window.matchMedia('(min-width: 761px)').matches) input.focus({ preventScroll: true });
  }

  const grid = list => h('div', { class: 'people-grid' }, list.map(p => personTile(p)));
  const restBox = h('div');
  const showRest = () => restBox.replaceChildren(grid(rest));
  main.replaceChildren(
    pageHead('People', h('span', { class: 'hint' },
      people.length.toLocaleString() + (people.length === 1 ? ' person' : ' people') + ' in ' + r.scanned.toLocaleString() + ' pictures' +
      (r.left ? ' · looking at ' + r.left.toLocaleString() + ' more' : ''))),
    askBox,
    named.length ? [h('h3', null, 'Named'), grid(named)] : null,
    ask.length ? [h('h3', { style: 'margin-top:22px' }, 'Not named yet'), grid(ask)] : null,
    rest.length ? [h('h3', { style: 'margin-top:22px' }, 'In only a few pictures'), restBox] : null,
    hiddenOnes.length ? [h('h3', { style: 'margin-top:22px' }, 'Hidden'), grid(hiddenOnes)] : null,
    h('p', { class: 'hint', style: 'margin-top:22px' },
      r.hidden ? h('a', { href: showHidden ? '#/people' : '#/people?hidden=1' }, showHidden ? 'Leave the hidden people out' : 'Show hidden (' + r.hidden + ')') : null,
      r.hidden ? ' · ' : null,
      'Faces are found and compared on your own computers. Nothing about them leaves home.'));
  if (rest.length > 12) restBox.replaceChildren(h('button', { onclick: showRest }, 'Show ' + rest.length.toLocaleString() + ' people'));
  else showRest();
  showAsk();
}

// Choosing one of the other people, for merging.
function pickPerson(title, text, people) {
  return new Promise(resolve => {
    const filter = h('input', { type: 'search', placeholder: 'Find by name…', 'aria-label': 'Find by name' });
    const box = h('div', { class: 'people-grid pick' });
    const paint = () => {
      const q = filter.value.trim().toLowerCase();
      box.replaceChildren(people.filter(p => !q || (p.name || '').toLowerCase().includes(q)).slice(0, 120)
        .map(p => personTile(p, () => { resolve(p); closeModal(); })));
    };
    filter.addEventListener('input', paint);
    paint();
    openModal(h('div', null, h('h2', null, title), h('p', { class: 'hint' }, text), filter, box,
      h('div', { class: 'modal-actions' }, h('button', { onclick: () => { resolve(null); closeModal(); } }, 'Cancel'))),
      { wide: true, onClose: () => resolve(null) });
  });
}

// #/person?id=12 shows the pictures one person is in.
async function renderPerson(params, main) {
  const id = params.get('id');
  let r;
  try { r = await api('GET', '/people/' + encodeURIComponent(id)); }
  catch (e) {
    if (e.status !== 404) throw e;
    main.replaceChildren(pageHead('Person'), h('div', { class: 'empty' }, 'This person is not there any more: perhaps it was merged into another. ', h('a', { href: '#/people' }, 'All people')));
    return;
  }
  const p = r.person;
  const act = async (fn, done) => { try { await fn(); if (done) toast(done, 'ok'); route(); } catch (e) { toast(friendly(e), 'err'); } };
  const rename = async () => {
    const all = await api('GET', '/people').catch(() => ({ people: [] }));
    const names = (all.people || []).filter(o => o.name && o.id !== p.id).map(o => o.name);
    const { input, list } = nameField(names, p.name);
    const name = await new Promise(resolve => {
      openModal(h('form', { class: 'stack', onsubmit: e => { e.preventDefault(); resolve(input.value.trim()); closeModal(); } },
        h('h2', null, p.name ? 'Rename' : 'Who is this?'),
        h('p', { class: 'hint' }, 'A name that another person already has puts the two together.'),
        input, list,
        h('div', { class: 'modal-actions' },
          h('button', { type: 'button', onclick: () => { resolve(null); closeModal(); } }, 'Cancel'),
          h('button', { type: 'submit', class: 'primary' }, 'Save'))), { onClose: () => resolve(null) });
      setTimeout(() => { input.focus(); input.select(); }, 0);
    });
    if (name == null || name === p.name) return;
    try {
      const out = await api('PATCH', '/people/' + p.id, { name });
      if (out.person && out.person.id !== p.id) { toast('Added to ' + out.person.name, 'ok'); nav('person', { id: out.person.id }); }
      else route();
    } catch (e) { toast(friendly(e), 'err'); }
  };
  const merge = async () => {
    const all = await api('GET', '/people?hidden=1');
    const other = await pickPerson('Merge with…', 'Choose the group of pictures that shows the same person as this one.', (all.people || []).filter(o => o.id !== p.id));
    if (!other) return;
    act(() => api('POST', '/people/' + p.id + '/merge', { from: [other.id] }), 'Merged');
  };

  // Taking faces out that are somebody else's.
  const review = async () => {
    const f = await api('GET', '/people/' + p.id + '/faces?limit=1000');
    const chosen = new Set();
    const count = h('span', { class: 'hint' });
    const paint = () => { count.textContent = chosen.size ? chosen.size + ' chosen' : 'Click the faces that are not ' + (p.name || 'this person') + '.'; out.disabled = !chosen.size; };
    const out = h('button', { class: 'primary', onclick: async () => {
      try {
        await api('POST', '/faces/move', { faces: [...chosen], person: 'none' });
        closeModal(); toast('Taken out', 'ok'); route();
      } catch (e) { toast(friendly(e), 'err'); }
    } }, 'Not this person');
    const tiles = (f.faces || []).map(x => {
      const b = h('button', { class: 'face-pick', type: 'button', onclick: () => { if (chosen.has(x.id)) chosen.delete(x.id); else chosen.add(x.id); b.classList.toggle('on', chosen.has(x.id)); paint(); } },
        faceImg({ file: x.file, face: x.id }));
      return b;
    });
    paint();
    openModal(h('div', null, h('h2', null, 'Faces of ' + (p.name || 'this person')),
      h('p', { class: 'hint' }, f.total.toLocaleString() + ' faces, the doubtful ones first.' + (f.total > tiles.length ? ' The first ' + tiles.length + ' are shown.' : '')),
      h('div', { class: 'face-grid' }, tiles),
      h('div', { class: 'modal-actions' }, count, h('span', { class: 'grow' }), h('button', { onclick: closeModal }, 'Close'), out)), { wide: true });
  };

  const same = (r.maybeSame || []);
  const sameBox = h('div');
  const paintSame = () => sameBox.replaceChildren(same.length ? h('div', { class: 'card same' },
    h('h3', null, 'The same person?'),
    h('div', { class: 'same-row' }, same.map(o => h('div', { class: 'same-one' },
      h('a', { href: '#/person?id=' + o.id, title: 'See the pictures' }, o.cover ? faceImg(o.cover) : null),
      h('div', null, h('b', null, o.name || 'Not named'), h('div', { class: 'hint small' }, picturesText(o.pictures))),
      h('div', { class: 'row' },
        h('button', { class: 'small primary', onclick: () => act(() => api('POST', '/people/' + p.id + '/merge', { from: [o.id] }), 'Merged') }, 'Yes'),
        h('button', { class: 'small', onclick: async () => {
          try { await api('POST', '/people/' + p.id + '/different', { other: o.id }); same.splice(same.indexOf(o), 1); paintSame(); }
          catch (e) { toast(friendly(e), 'err'); }
        } }, 'No')))))) : null);
  paintSame();

  const items = [];
  const grid = h('div', { class: 'tl-grid pg' });
  const more = h('div', { class: 'more-row' });
  const holder = h('div');
  const sel = selectionFor(grid, holder, () => p.name || 'Person');
  const span = dateSpan(p.first, p.last);
  main.replaceChildren(
    h('div', { class: 'page-head person-head' },
      h('div', { class: 'row' }, p.cover ? faceImg(p.cover, 'face head') : null,
        h('div', null, h('h1', null, p.name || 'Who is this?'),
          h('div', { class: 'hint' }, picturesText(p.pictures) + (span ? ' · ' + span : '') + (p.hidden ? ' · hidden' : '')))),
      h('div', { class: 'row' },
        h('button', { class: p.name ? 'small' : 'small primary', onclick: rename }, p.name ? 'Rename' : 'Name'),
        h('button', { class: 'small', onclick: () => merge().catch(e => toast(friendly(e), 'err')) }, 'Merge with…'),
        h('button', { class: 'small', onclick: () => review().catch(e => toast(friendly(e), 'err')) }, 'Review faces'),
        h('button', { class: 'small', onclick: () => act(() => api('PATCH', '/people/' + p.id, { hidden: !p.hidden })) }, p.hidden ? 'Show among people' : 'Hide'),
        h('button', { class: 'small', onclick: sel.toggle }, 'Select'),
        h('a', { href: '#/people', class: 'small' }, '← People'))),
    sameBox, holder, grid, more);
  const load = async () => {
    more.replaceChildren(h('span', { class: 'muted' }, 'Loading…'));
    const ph = await api('GET', '/people/' + p.id + '/photos?limit=300&offset=' + items.length);
    const from = items.length;
    items.push(...(ph.items || []));
    grid.append(...photoTiles(items, from));
    sel.paint();
    more.replaceChildren(items.length < ph.total ? h('button', { onclick: () => load().catch(e => toast(friendly(e), 'err')) }, 'Show more (' + (ph.total - items.length).toLocaleString() + ' left)') : '');
  };
  await load();
}

// The faces in a picture, for the viewer's info panel.
function facesRow(info, go) {
  const faces = info.faces || [];
  if (!faces.length) return null;
  const file = info.file.id;
  return h('div', { class: 'pv-faces' }, faces.map(f => {
    const p = f.person;
    const who = async () => {
      if (p) { go('person', { id: p.id }); return; }
      const name = await promptBox('Who is this?', 'Name');
      if (!name) return;
      try {
        const made = await api('POST', '/faces/move', { faces: [f.id], person: 'new' });
        await api('PATCH', '/people/' + made.person.id, { name });
        toast('Named ' + name, 'ok');
      } catch (e) { toast(friendly(e), 'err'); }
    };
    return h('button', { class: 'pv-face', title: p ? (p.name || 'Not named yet') + ': see every picture' : 'Give this face a name', onclick: who },
      faceImg({ file, face: f.id }), h('span', null, p && p.name ? p.name : '?'));
  }));
}

// ---------- summary ----------
// One tooltip for every chart: it follows the pointer over a mark.
let vizTip = null;
function tip(el, text) {
  const show = e => {
    if (!vizTip) { vizTip = h('div', { class: 'viz-tip', role: 'tooltip' }); document.body.append(vizTip); }
    vizTip.replaceChildren(...[].concat(typeof text === 'function' ? text() : text));
    vizTip.style.display = 'block';
    const r = vizTip.getBoundingClientRect();
    vizTip.style.left = Math.max(6, Math.min(window.innerWidth - r.width - 6, e.clientX - r.width / 2)) + 'px';
    vizTip.style.top = (e.clientY - r.height - 14 < 6 ? e.clientY + 18 : e.clientY - r.height - 14) + 'px';
  };
  el.addEventListener('pointerenter', show);
  el.addEventListener('pointermove', show);
  el.addEventListener('pointerleave', () => { if (vizTip) vizTip.style.display = 'none'; });
  el.addEventListener('focus', () => { const r = el.getBoundingClientRect(); show({ clientX: r.left + r.width / 2, clientY: r.top }); });
  el.addEventListener('blur', () => { if (vizTip) vizTip.style.display = 'none'; });
  return el;
}
const tipLine = (label, value) => h('div', null, h('b', null, value), ' ', label);
// A round number at or above v for the top of an axis.
function niceTop(v) {
  if (v <= 0) return 1;
  const p = Math.pow(10, Math.floor(Math.log10(v)));
  for (const m of [1, 2, 2.5, 5, 10]) if (m * p >= v) return m * p;
  return 10 * p;
}
const compact = n => n >= 10000 ? (n / 1000).toFixed(n >= 100000 ? 0 : 1).replace(/\.0$/, '') + 'k' : n.toLocaleString();

// Columns over a baseline: one or two series stacked, with a few grid lines.
function columns(rows, { series, height = 180, every = 1, onclick }) {
  const top = niceTop(Math.max(1, ...rows.map(r => r.values.reduce((a, b) => a + b, 0))));
  const plot = h('div', { class: 'cols', style: 'height:' + height + 'px' });
  for (const f of [0.5, 1]) plot.append(h('div', { class: 'cols-line', style: 'bottom:' + (f * 100) + '%' }, h('span', null, compact(top * f))));
  const bars = h('div', { class: 'cols-bars' });
  rows.forEach((r, i) => {
    const total = r.values.reduce((a, b) => a + b, 0);
    const col = h('button', { class: 'col', type: 'button', 'aria-label': r.label + ': ' + total.toLocaleString(), onclick: onclick ? () => onclick(r) : null },
      h('div', { class: 'col-stack' }, r.values.map((v, k) => v ? h('div', { class: 'col-seg s' + (k + 1), style: 'height:' + Math.max(v / top * 100, 0.8) + '%' }) : null).reverse()),
      h('span', { class: 'col-label' }, i % every === 0 ? r.short || r.label : ''));
    if (!onclick) col.classList.add('still');
    tip(col, () => [h('div', { class: 'viz-tip-title' }, r.label),
      ...r.values.map((v, k) => series.length > 1 ? h('div', null, h('i', { class: 'key s' + (k + 1) }), h('b', null, v.toLocaleString()), ' ', series[k]) : tipLine(series[0], v.toLocaleString())),
      series.length > 1 ? tipLine('in all', total.toLocaleString()) : null].filter(Boolean));
    bars.append(col);
  });
  plot.append(bars);
  return h('div', { class: 'viz' },
    series.length > 1 ? h('div', { class: 'legend' }, series.map((s, k) => h('span', null, h('i', { class: 'key s' + (k + 1) }), s))) : null,
    plot);
}

// Rows of horizontal bars with the value at the end.
function barList(rows, onclick, wide) {
  const top = Math.max(1, ...rows.map(r => r.count));
  return h('div', { class: 'bars' + (wide ? ' wide' : '') }, rows.map(r => {
    const row = h(onclick ? 'button' : 'div', { class: 'bar-row', type: onclick ? 'button' : null, onclick: onclick ? () => onclick(r) : null },
      h('span', { class: 'bar-name', title: r.title || r.name }, r.name),
      h('span', { class: 'bar-track' }, h('span', { class: 'bar-fill', style: 'width:' + Math.max(r.count / top * 100, 1) + '%' })),
      h('span', { class: 'bar-value' }, r.count.toLocaleString()));
    return row;
  }));
}

// Months as a grid, a row per year: the darker, the more pictures.
function monthGrid(months) {
  const by = new Map(months.map(m => [m.name, m.count]));
  const years = [...new Set(months.map(m => m.name.slice(0, 4)))].sort().reverse();
  const top = Math.max(1, ...months.map(m => m.count));
  const names = Array.from({ length: 12 }, (_, i) => new Date(2000, i, 1).toLocaleDateString(undefined, { month: 'short' }));
  const level = n => n ? 1 + Math.min(4, Math.floor(Math.sqrt(n / top) * 4.999)) : 0; // by area: a few busy months do not wash out the rest
  const grid = h('div', { class: 'heat' }, h('span'), names.map(n => h('span', { class: 'heat-head' }, n[0])));
  for (const y of years) {
    grid.append(h('span', { class: 'heat-year' }, y));
    for (let m = 1; m <= 12; m++) {
      const key = y + '-' + String(m).padStart(2, '0'), n = by.get(key) || 0;
      const cell = h(n ? 'button' : 'span', { class: 'heat-cell l' + level(n), type: n ? 'button' : null, 'aria-label': names[m - 1] + ' ' + y + ': ' + n.toLocaleString(), onclick: n ? () => nav('photos', { at: key }) : null });
      tip(cell, () => [h('div', { class: 'viz-tip-title' }, names[m - 1] + ' ' + y), tipLine(n === 1 ? 'picture' : 'pictures', n.toLocaleString())]);
      grid.append(cell);
    }
  }
  return h('div', { class: 'viz' }, grid,
    h('div', { class: 'legend heat-legend' }, 'Fewer', [1, 2, 3, 4, 5].map(l => h('i', { class: 'heat-cell l' + l })), 'More'));
}

// A small map of the world with the countries and towns there are pictures
// from. It is a picture, not a map to move about in: a click opens the map.
function miniMap(places) {
  const canvas = h('canvas', { class: 'mini-map', role: 'img', 'aria-label': 'The world, with the places your pictures were taken in' });
  const wrap = h('a', { class: 'mini-map-wrap map-wrap', href: '#/map?show=places', title: 'Open the map' }, canvas);
  const visited = new Set((places.countries || []).map(c => c.cc));
  const towns = (places.towns || []).filter(t => t.lat != null);
  let world = null;
  const draw = () => {
    const r = wrap.getBoundingClientRect();
    if (!r.width) return;
    const dpr = window.devicePixelRatio || 1, W = r.width, H = r.height;
    canvas.width = Math.round(W * dpr); canvas.height = Math.round(H * dpr);
    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const css = getComputedStyle(wrap), color = n => css.getPropertyValue(n).trim();
    ctx.fillStyle = color('--map-sea'); ctx.fillRect(0, 0, W, H);
    // The world from 72° north to 56° south.
    const y0 = mercY(72), y1 = mercY(-56), S = Math.min(W, H / (y1 - y0)), ox = (W - S) / 2, oy = (H - S * (y1 - y0)) / 2;
    const X = x => ox + x * S, Y = y => oy + (y - y0) * S;
    if (world) {
      for (const pass of [false, true]) {
        ctx.beginPath();
        for (const l of world.land) {
          if (visited.has(l.code) !== pass) continue;
          for (const ring of l.rings) {
            ctx.moveTo(X(ring[0]), Y(ring[1]));
            for (let i = 2; i < ring.length; i += 2) ctx.lineTo(X(ring[i]), Y(ring[i + 1]));
            ctx.closePath();
          }
        }
        ctx.fillStyle = color(pass ? '--map-visited' : '--map-land'); ctx.fill('evenodd');
        ctx.lineWidth = 0.6; ctx.strokeStyle = color('--map-border'); ctx.stroke();
      }
    }
    for (const t of towns.slice().sort((a, b) => b.count - a.count)) {
      const rad = Math.max(2.2, Math.min(6, 1.6 + Math.sqrt(t.count) * 0.12));
      ctx.beginPath(); ctx.arc(X(mercX(t.lon)), Y(mercY(t.lat)), rad, 0, 2 * Math.PI);
      ctx.fillStyle = color('--map-dot'); ctx.fill();
      ctx.lineWidth = 1; ctx.strokeStyle = color('--map-land'); ctx.stroke();
    }
  };
  loadWorld().then(w => { world = w; draw(); }).catch(() => {});
  const ro = new ResizeObserver(draw);
  ro.observe(wrap);
  window.addEventListener('hb-themechange', draw);
  onLeave(() => { ro.disconnect(); window.removeEventListener('hb-themechange', draw); });
  return wrap;
}

async function renderSummary(params, main) {
  let s;
  try { s = await api('GET', '/summary'); }
  catch (e) {
    if (e.status !== 404) throw e;
    main.replaceChildren(pageHead('Summary'), pageEmpty('summary', e.code === 'not_enabled'
      ? 'The summary needs the photo index. Add a "search" section to homebackup.json on the server (see the README), then restart homebackupd.'
      : 'This server is too old for the summary. Update homebackupd.'));
    return;
  }
  if (!s.pictures) { main.replaceChildren(pageHead('Summary'), pageEmpty('summary', 'No photos yet.')); return; }
  const places = await api('GET', '/places?limit=2000').catch(() => ({}));
  const first = wallDate(s.first), last = wallDate(s.last);
  const longDate = d => d.toLocaleDateString(undefined, { year: 'numeric', month: 'long', day: 'numeric' });
  const dayDate = k => new Date(+k.slice(0, 4), +k.slice(5, 7) - 1, +k.slice(8, 10));
  const years = first && last ? last.getFullYear() - first.getFullYear() + 1 : 0;
  const hours = Math.round(s.videoSeconds / 3600);
  const stat = (value, label, sub, href) => h(href ? 'a' : 'div', { class: 'stat', href },
    h('div', { class: 'stat-value' }, value), h('div', { class: 'stat-label' }, label), sub ? h('div', { class: 'stat-sub' }, sub) : null);
  const card = (title, sub, ...body) => h('section', { class: 'card sum-card' }, h('h2', null, title), sub ? h('p', { class: 'hint' }, sub) : null, body);

  const weekdays = Array.from({ length: 7 }, (_, i) => new Date(2024, 0, 1 + i).toLocaleDateString(undefined, { weekday: 'short' })); // 1 Jan 2024 was a Monday
  const busiestDay = s.weekdays.indexOf(Math.max(...s.weekdays)), busiestHour = s.hours.indexOf(Math.max(...s.hours));
  const hourName = hh => new Date(2000, 0, 1, hh).toLocaleTimeString(undefined, { hour: 'numeric' });
  const kinds = [['photo', 'Photos of the world'], ['screenshot', 'Screenshots'], ['document', 'Documents'], ['other', 'Other'], ['', 'Not described yet']]
    .map(([k, name]) => ({ name, count: (s.kinds || {})[k] || 0 })).filter(k => k.count);
  const unplaced = s.pictures - s.located;

  main.replaceChildren(
    pageHead('Summary', h('span', { class: 'hint' }, first && last ? longDate(first) + ' – ' + longDate(last) : '')),
    h('div', { class: 'stats' },
      stat(s.pictures.toLocaleString(), 'pictures', s.photos.toLocaleString() + ' photos · ' + s.videos.toLocaleString() + ' videos', '#/photos'),
      stat(years ? String(years) : '–', years === 1 ? 'year' : 'years', s.days.toLocaleString() + ' days with pictures'),
      stat(String(s.countries), s.countries === 1 ? 'country' : 'countries', s.towns.toLocaleString() + ' towns', '#/map?show=places'),
      s.peopleCount ? stat(s.peopleCount.toLocaleString(), s.peopleCount === 1 ? 'person' : 'people', 'found in your pictures', '#/people') : null,
      stat(fmtBytes(s.bytes), 'on disk', hours >= 1 ? hours.toLocaleString() + (hours === 1 ? ' hour' : ' hours') + ' of video' : Math.round(s.videoSeconds / 60) + ' minutes of video')),

    h('div', { class: 'sum-grid' },
      card('Through the years', 'How many pictures each year has. Click a year to open it in the timeline.',
        columns(s.years.map(y => ({ label: String(y.year), short: s.years.length > 14 ? "'" + String(y.year).slice(2) : String(y.year), values: [y.photos, y.videos], year: y.year })),
          { series: ['photos', 'videos'], onclick: r => nav('photos', { at: r.year + '-12' }) })),
      card('Month by month', 'Each square is a month. Click one to open it.', monthGrid(s.months)),

      card('Where', s.located.toLocaleString() + ' pictures have a place' + (unplaced ? '; ' + unplaced.toLocaleString() + ' do not' : '') + '.',
        miniMap(places),
        h('div', { class: 'facts' },
          s.home ? h('div', null, h('b', null, s.home.label), h('span', null, 'where most pictures were taken')) : null,
          s.farthest ? h('div', null, h('b', null, s.farthest.label), h('span', null, 'farthest from there: ' + Math.round(s.farthestKm).toLocaleString() + ' km')) : null),
        h('div', { class: 'two' },
          h('div', null, h('h3', null, 'Countries'), barList(s.topCountries.slice(0, 8).map(c => ({ name: c.label, count: c.count, key: c.key })), r => nav('place', { key: r.key }))),
          h('div', null, h('h3', null, 'Towns'), barList(s.topTowns.slice(0, 8).map(c => ({ name: c.name, title: c.label, count: c.count, key: c.key })), r => nav('place', { key: r.key })))),
        h('p', { style: 'margin:12px 0 0' }, h('a', { href: '#/map?show=places' }, 'Open the map of places →'))),

      s.people.length ? card('Who', 'The people in the most pictures.',
        h('div', { class: 'people-grid' }, s.people.map(p => personTile(p))),
        h('p', { style: 'margin:12px 0 0' }, h('a', { href: '#/people' }, 'All people →'))) : null,

      card('When', 'Most pictures are taken on ' + new Date(2024, 0, 1 + busiestDay).toLocaleDateString(undefined, { weekday: 'long' }) + 's, and around ' + hourName(busiestHour) + '.',
        h('div', { class: 'two' },
          h('div', null, h('h3', null, 'Day of the week'), columns(s.weekdays.map((n, i) => ({ label: new Date(2024, 0, 1 + i).toLocaleDateString(undefined, { weekday: 'long' }), short: weekdays[i], values: [n] })), { series: ['pictures'], height: 130 })),
          h('div', null, h('h3', null, 'Hour of the day'), columns(s.hours.map((n, i) => ({ label: hourName(i) + ' – ' + hourName((i + 1) % 24), short: hourName(i).replace(/\s/g, '').toLowerCase(), values: [n] })), { series: ['pictures'], height: 130, every: 6 })))),

      card('What', 'What the pictures show, as the model described them. Click a word to see its pictures.',
        s.tags.length ? wordCloudBox(s.tags) : h('p', { class: 'hint' }, 'Nothing is described yet.'),
        kinds.length > 1 ? [h('h3', { style: 'margin-top:14px' }, 'Kinds of pictures'), barList(kinds)] : null),

      s.cameras.length ? card('With what', 'The cameras the pictures were taken with.',
        barList(s.cameras.slice(0, 8).map(c => ({ name: c.name, count: c.count })), r => nav('search', { q: r.name }))) : null,

      card('Records', null,
        h('div', { class: 'facts' },
          s.streak && s.streak.days > 1 ? h('div', null, h('b', null, s.streak.days + ' days in a row'), h('span', null, 'the longest run with pictures every day, ' + longDate(dayDate(s.streak.from)) + ' – ' + longDate(dayDate(s.streak.to)))) : null,
          s.live ? h('div', null, h('b', null, s.live.toLocaleString() + ' Live Photos'), h('span', null, 'photos that move')) : null,
          s.stacks ? h('div', null, h('b', null, s.stacks.toLocaleString() + ' stacks'), h('span', null, 'groups of similar pictures taken moments apart')) : null),
        s.busiest.length ? [h('h3', { style: 'margin-top:14px' }, 'The busiest days'),
          barList(s.busiest.map(d => ({ name: longDate(dayDate(d.day)) + (d.place ? ' · ' + d.place : ''), count: d.count, day: d.day })), r => nav('photos', { at: r.day.slice(0, 7) }), true)] : null)));
}

// The word cloud needs to know its width, so it is made once it is on the page.
function wordCloudBox(tags) {
  const box = h('div', { class: 'cloud-holder' });
  const fill = () => { const w = box.getBoundingClientRect().width; if (w) box.replaceChildren(wordCloud(tags, w)); };
  requestAnimationFrame(fill);
  return box;
}

// ---------- devices ----------
async function renderDevices(params, main) {
  const draw = async () => {
    const devices = await api('GET', '/devices');
    const me = session.deviceId;
    main.replaceChildren(
      pageHead('Devices', h('button', { class: 'primary', onclick: addDevice }, 'Add a device')),
      h('p', { class: 'hint' }, 'Every paired phone, Mac, and browser has its own key. Revoke one and it is signed out immediately.'),
      h('div', { class: 'card' }, devices.length === 0 ? pageEmpty('devices', 'No devices paired yet.') :
        h('table', null,
          h('thead', null, h('tr', null, h('th', null, 'Device'), h('th', null, 'Type'), h('th', null, 'Paired'), h('th', null, 'Last seen'), h('th', null))),
          h('tbody', null, devices.map(d => h('tr', null,
            h('td', null, h('div', { class: 'name-cell' }, h('span', { class: 'icon' }, platformIcon(d.platform)), h('span', { class: 'name' }, h('b', null, d.name), d.id === me ? h('span', { class: 'badge', style: 'margin-left:8px' }, 'this browser') : null))),
            h('td', null, platformLabel(d.platform)),
            h('td', { title: fmtDate(d.created) }, fmtAgo(d.created)),
            h('td', { title: fmtDate(d.lastSeen) }, d.lastSeen ? fmtAgo(d.lastSeen) : h('span', { class: 'muted' }, 'never')),
            h('td', { class: 'actions' }, h('button', { class: 'small danger', onclick: async () => {
              if (!await confirmBox('Revoke ' + d.name + '?', 'That device is signed out right away and must pair again to reconnect. Its backed-up files stay on the server.', 'Revoke', true)) return;
              try { await api('DELETE', '/devices/' + encodeURIComponent(d.id)); toast('Revoked ' + d.name); if (d.id === me) { session.clear(); showSignIn('This browser was revoked.'); } else draw(); }
              catch (e) { toast(friendly(e), 'err'); }
            } }, 'Revoke'))))))));
  };
  await draw();
}

async function addDevice() {
  const codeEl = h('div', { class: 'code-big' }, '…');
  const left = h('div', { class: 'hint', style: 'text-align:center' });
  const err = h('div', { class: 'error hidden' });
  let timer = null, expires = null;
  const tick = () => {
    if (!expires) return;
    const s = Math.max(0, Math.round((expires - Date.now()) / 1000));
    left.textContent = s > 0 ? 'Valid for ' + Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0') : 'This code expired. Get a new one.';
  };
  const fetchCode = async () => {
    err.classList.add('hidden');
    try {
      const r = await api('POST', '/pair/codes');
      codeEl.textContent = r.code.slice(0, 3) + ' ' + r.code.slice(3);
      expires = new Date(r.expiresAt).getTime();
      tick();
    } catch (e) {
      codeEl.textContent = '— — —';
      err.textContent = e.status === 404 ? 'This server is too old to issue codes here. Update homebackupd, or run homebackupd pair on the server.' : friendly(e);
      err.classList.remove('hidden');
    }
  };
  const key = health && health.certFingerprint ? shortKey(health.certFingerprint) : null;
  openModal(h('div', null,
    h('h2', null, 'Add a device'),
    codeEl, left, err,
    key ? h('div', { class: 'keybox' }, h('div', { class: 'label' }, 'Server key'), h('div', { class: 'mono big' }, key), h('div', { class: 'hint' }, 'The new device must show this same key before you enter the code.')) : null,
    h('ol', { class: 'steps' },
      h('li', null, h('b', null, 'iPhone or iPad: '), 'open the HomeBackup app, choose this server, check the key, and enter the code.'),
      h('li', null, h('b', null, 'Mac: '), 'install HomeBackup, click its menu bar icon, then ', h('i', null, 'Connect to your home server…')),
      h('li', null, h('b', null, 'Another browser: '), 'open ', h('span', { class: 'mono' }, location.origin), ' and choose ', h('i', null, 'Pair this browser'), '.')),
    h('div', { class: 'modal-actions' },
      h('button', { onclick: fetchCode }, 'New code'),
      h('button', { class: 'primary', onclick: closeModal }, 'Done'))),
    { onClose: () => clearInterval(timer) });
  timer = setInterval(tick, 1000);
  await fetchCode();
}

// ---------- activity (log) ----------
function parseLogLine(line) {
  // slog text: time=... level=INFO msg="..." k=v ...  or Go's log package: 2026/11/13 00:19:25 message
  const out = { time: '', level: '', msg: '', attrs: [] };
  const m = line.match(/^(\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}) (.*)$/);
  if (m && !line.startsWith('time=')) {
    out.time = m[1].slice(11); out.level = line.includes('error') ? 'WARN' : 'INFO'; out.msg = m[2];
    return out;
  }
  const re = /([A-Za-z_.]+)=("(?:[^"\\]|\\.)*"|\S*)/g;
  let k;
  while ((k = re.exec(line))) {
    let v = k[2];
    if (v.startsWith('"')) { try { v = JSON.parse(v); } catch { v = v.slice(1, -1); } }
    if (k[1] === 'time') out.time = v.replace(/^\d{4}-\d{2}-\d{2}T/, '').replace(/\.\d+/, '').replace(/[+-]\d{2}:\d{2}$/, '');
    else if (k[1] === 'level') out.level = v;
    else if (k[1] === 'msg') out.msg = v;
    else out.attrs.push(k[1] + '=' + v);
  }
  if (!out.msg && !out.attrs.length) out.msg = line;
  return out;
}

async function renderActivity(params, main) {
  const filter = h('input', { placeholder: 'Filter…', style: 'max-width:260px' });
  const hideHttp = h('input', { type: 'checkbox', checked: true });
  const live = h('input', { type: 'checkbox', checked: true });
  const box = h('div', { class: 'log' });
  let lines = [];
  const draw = () => {
    const q = filter.value.toLowerCase();
    const rows = [];
    for (const line of lines) {
      const p = parseLogLine(line);
      if (hideHttp.checked && p.msg === 'http' && !p.attrs.some(a => /^status=[45]/.test(a))) continue;
      if (q && !line.toLowerCase().includes(q)) continue;
      rows.push(h('div', { class: 'line' }, h('span', { class: 't' }, p.time), h('span', { class: 'lvl ' + p.level }, p.level), h('span', null, p.msg, p.attrs.length ? h('span', { class: 'attrs' }, '  ' + p.attrs.join(' ')) : null)));
    }
    const atBottom = box.scrollTop + box.clientHeight >= box.scrollHeight - 20;
    box.replaceChildren(...(rows.length ? rows : [h('div', { class: 'empty' }, lines.length ? 'Nothing matches.' : 'No log lines yet.')]));
    if (atBottom) box.scrollTop = box.scrollHeight;
  };
  const load = async () => { const r = await api('GET', '/log?n=500'); lines = r.lines || []; draw(); };
  filter.addEventListener('input', draw);
  hideHttp.addEventListener('change', draw);
  main.replaceChildren(
    pageHead('Activity', h('label', { class: 'row' }, live, 'Live'), h('label', { class: 'row' }, hideHttp, 'Hide routine requests'), filter, h('button', { class: 'small', onclick: load }, 'Refresh')),
    h('p', { class: 'hint' }, 'The most recent server log lines. The full log is on the server (macOS: ~/Library/Logs/homebackupd.log; Linux: journalctl -u homebackupd).'),
    box);
  await load();
  box.scrollTop = box.scrollHeight;
  liveTimer = setInterval(() => { if (live.checked) load().catch(() => {}); }, 5000);
}

// ---------- settings ----------
async function renderSettings(params, main) {
  const st = await dashboardStatus();
  status = st;
  const ret = st.retention || {};
  const copyBtn = (text) => h('button', { class: 'small', onclick: () => { navigator.clipboard && navigator.clipboard.writeText(text).then(() => toast('Copied')); } }, 'Copy');
  main.replaceChildren(
    pageHead('Settings'),
    h('div', { class: 'cards' },
      h('div', { class: 'card' },
        h('h3', null, 'This server'),
        h('dl', { class: 'kv' },
          h('dt', null, 'Listens on'), h('dd', { class: 'mono' }, st.listen || '', st.tls ? ' (HTTPS)' : ' (plain HTTP)'),
          h('dt', null, 'Discovery'), h('dd', null, st.bonjour ? 'On: apps find this server by name on the home network' : 'Off: enter the address by hand in the apps'),
          h('dt', null, 'Backup root'), h('dd', { class: 'mono' }, st.root),
          h('dt', null, 'Server key'), h('dd', { class: 'row' }, h('span', { class: 'mono' }, health && health.certFingerprint ? shortKey(health.certFingerprint) : 'none'), health && health.certFingerprint ? copyBtn(shortKey(health.certFingerprint)) : null),
          h('dt', null, 'Version'), h('dd', null, st.version))),
      h('div', { class: 'card' },
        h('h3', null, 'History'),
        h('dl', { class: 'kv' },
          h('dt', null, 'Trash'), h('dd', null, 'Deleted files are kept for ' + (ret.trashDays ?? '?') + ' days'),
          h('dt', null, 'Versions'), h('dd', null, 'Previous versions are kept for ' + (ret.versionDays ?? '?') + ' days, at most ' + (ret.maxVersions ?? '?') + ' per file')),
        h('p', { class: 'hint', style: 'margin-top:10px' }, 'Change these under "retention" in homebackup.json on the server.')),
      h('div', { class: 'card wide' },
        h('h3', null, 'Backup sources'),
        h('table', null,
          h('thead', null, h('tr', null, h('th', null, 'Name'), h('th', null, 'ID'), h('th', null, 'Type'), h('th', null, 'Schedule'), h('th', null, 'Options'))),
          h('tbody', null, st.sources.map(s => h('tr', null,
            h('td', null, sourceName(s)), h('td', { class: 'mono' }, s.id), h('td', { class: 'mono' }, s.type),
            h('td', null, s.schedule ? 'every ' + s.schedule.replace(/0m0s$|0s$/, '') : (s.type === 'drive' || s.type === 'device-upload' ? 'as changes arrive' : 'manual')),
            h('td', { class: 'mono small' }, s.options ? Object.entries(s.options).map(([k, v]) => k + ': ' + v).join(', ') : ''))))),
        h('p', { class: 'hint', style: 'margin-top:10px' }, 'Sources live in homebackup.json on the server. After editing it, restart homebackupd: on macOS ', h('code', null, 'launchctl kickstart -k gui/$(id -u)/com.homebackup.homebackupd'), ', on Linux ', h('code', null, 'sudo systemctl restart homebackupd'), '.')),
      h('div', { class: 'card wide' },
        h('h3', null, 'This browser'),
        h('p', null, 'This browser is paired as a device of its own. Signing out removes its key from the server.'),
        h('div', { class: 'row' },
          h('button', { class: 'danger', onclick: async () => {
            if (!await confirmBox('Sign out of this browser?', 'You will need a new pairing code to come back.', 'Sign out', true)) return;
            const me = session.deviceId;
            if (me) { try { await api('DELETE', '/devices/' + encodeURIComponent(me)); } catch {} }
            session.clear();
            showSignIn('Signed out.');
          } }, 'Sign out'),
          h('a', { class: 'btn', href: 'https://github.com/LeoHChen/homebackup#readme', target: '_blank', rel: 'noopener' }, 'Documentation')))));
}

// ---------- boot ----------
(async function boot() {
  if (session.token) await start(); else await showSignIn();
})();
