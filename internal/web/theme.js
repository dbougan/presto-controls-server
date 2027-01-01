// Runs before the page is drawn. The choice stays in this browser; until there
// is one, the system's light or dark setting counts.
'use strict';
(() => {
  const root = document.documentElement, system = matchMedia('(prefers-color-scheme: dark)');
  const stored = () => { try { return localStorage.getItem('theme'); } catch { return null; } };
  const show = () => { root.dataset.theme = stored() || (system.matches ? 'dark' : 'light'); };
  root.dataset.js = '';
  show();
  system.addEventListener('change', show);
  addEventListener('storage', show);
  document.addEventListener('click', e => {
    if (!e.target.closest('.theme')) return;
    const next = root.dataset.theme === 'dark' ? 'light' : 'dark';
    try { localStorage.setItem('theme', next); } catch { /* then only for this page */ }
    root.dataset.theme = next;
  });
})();
