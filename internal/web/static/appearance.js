// Apply the browser's saved appearance before the stylesheet paints the page.
(() => {
  'use strict';
  const key = 'hb.appearance';
  const os = window.matchMedia('(prefers-color-scheme: dark)');
  const valid = value => ['light', 'dark'].includes(value) ? value : 'system';
  let choice = 'system';
  try { choice = valid(localStorage.getItem(key)); } catch {}
  function paint() {
    const root = document.documentElement;
    const theme = choice === 'system' ? (os.matches ? 'dark' : 'light') : choice;
    if (root.dataset.theme !== theme) {
      root.dataset.theme = theme;
      window.dispatchEvent(new Event('hb-themechange'));
    }
    document.querySelectorAll('[data-theme-choice]').forEach(button => {
      button.setAttribute('aria-pressed', String(button.dataset.themeChoice === choice));
    });
  }
  paint();
  document.addEventListener('DOMContentLoaded', paint);
  document.addEventListener('click', event => {
    const button = event.target.closest('[data-theme-choice]');
    if (!button) return;
    choice = valid(button.dataset.themeChoice);
    try { localStorage.setItem(key, choice); } catch {}
    paint();
  });
  os.addEventListener('change', paint);
  window.addEventListener('storage', event => {
    if (event.key === key || event.key === null) {
      choice = valid(event.newValue);
      paint();
    }
  });
})();
