// Small things on every page. Nothing here is needed to use it.
'use strict';
(() => {
  // Old links: Lights and the favorites were parts of the Settings page.
  const moved = { '#lights': 'lights', '#favorites': 'music' }[location.hash];
  if (moved && /^\/device\/[^/]+\/settings$/.test(location.pathname) && !location.search) {
    location.replace('?tab=' + moved);
    return;
  }

  // Back from a page for one task, or after a button reloaded the page: the
  // focus goes to where it was. On a page that reloads itself, too.
  const key = 'presto-focus', here = location.pathname + location.search;
  const store = id => { try { sessionStorage.setItem(key, JSON.stringify({ here, id })); } catch { /* no matter */ } };
  let last = null;
  try { last = JSON.parse(sessionStorage.getItem(key)); } catch { /* none */ }
  if (last && last.here === here) {
    let el = document.getElementById(last.id);
    if (el && el.disabled) el = el.parentElement.querySelector('button:not(:disabled), a');
    if (el) {
      el.focus();
      // The jump to the address's #place, just after loading, takes it away.
      addEventListener('load', () => setTimeout(() => { if (document.activeElement === document.body) el.focus({ preventScroll: true }); }));
    }
  }
  if (last && !('form' in document.body.dataset)) sessionStorage.removeItem(key);
  document.addEventListener('click', e => {
    const el = e.target.closest('main a[id], main button[id]');
    if (el && !('form' in document.body.dataset)) store(el.id);
  });
  if (document.querySelector('meta[http-equiv=refresh]')) {
    addEventListener('pagehide', () => {
      const el = document.activeElement;
      if (el && el.id && el.closest('main') && !sessionStorage.getItem(key)) store(el.id);
    });
  }

  // The sample phone shows the title while it is typed.
  const title = document.getElementById('home_title'), shown = document.getElementById('preview-title');
  if (title && shown) title.addEventListener('input', () => { shown.textContent = title.value.trim(); });
})();
