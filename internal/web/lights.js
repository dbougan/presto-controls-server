// The editor for a phone's light presets. It changes the form's text field,
// which the server checks and saves as before, and the sample phone beside it.
// No light changes, and nothing is sent before "Save lights".
'use strict';
(() => {
  const form = document.querySelector('form#lights');
  if (!form) return;
  const $ = id => document.getElementById(id);
  const list = $('presets'), editor = $('editor'), room = $('room-choice'), script = $('script-choice');
  const text = form.elements.presets, words = form.dataset.words.split(', '), max = Number(form.dataset.max);
  const icon = name => $('preset-icons').content.querySelector(`[data-icon="${name}"]`).firstElementChild.cloneNode(true);

  const presets = [...list.children].map(li => ({
    name: li.dataset.name, brightness: Number(li.dataset.brightness),
    kelvin: Number(li.dataset.kelvin), colors: li.dataset.colors,
  }));
  let chosen = Math.min(1, presets.length - 1); // the one the sample phone shows as on
  let editing = -1, before = null;              // before: what it was; null for a new one
  let asText = 'broken' in form.dataset, leaving = false;

  const iconOf = p => !p.kelvin ? 'palette' : p.brightness < 12 ? 'moon-star' : p.brightness < 60 ? 'sunset' : 'sun';
  const line = p => `${p.name} = ${p.kelvin ? 'white ' + p.kelvin : p.colors} ${p.brightness}%\n`;
  const now = () => JSON.stringify([room.value, script.value, asText ? text.value : presets.map(line).join('')]);
  const write = () => { if (!asText) text.value = presets.map(line).join(''); };

  // ------------------------------------------------------------ drawing

  function drawList() {
    list.replaceChildren(...presets.map((p, i) => {
      const li = $('preset-row').content.firstElementChild.cloneNode(true);
      li.classList.toggle('active', i === chosen);
      li.querySelector('.tileicon').append(icon(iconOf(p)));
      li.querySelector('strong').textContent = p.name;
      li.querySelector('small').textContent = `${p.brightness}% · ${p.kelvin ? p.kelvin + ' K' : p.colors}`;
      const [open, up, down, edit] = li.querySelectorAll('button');
      up.setAttribute('aria-label', `Move ${p.name} up`);
      down.setAttribute('aria-label', `Move ${p.name} down`);
      edit.setAttribute('aria-label', `Edit ${p.name}`);
      up.disabled = i === 0;
      down.disabled = i === presets.length - 1;
      open.onclick = () => openEditor(i);
      edit.onclick = () => openEditor(i);
      up.onclick = () => move(i, -1);
      down.onclick = () => move(i, 1);
      return li;
    }));
    $('add-preset').disabled = presets.length >= max;
  }

  function drawPhone() {
    const on = presets[chosen], percent = on ? on.brightness : 40;
    $('preview-lights').hidden = !room.value;
    $('preview-dark').hidden = !!room.value;
    $('preview-percent').textContent = percent + '%';
    $('preview-rail').querySelector('rect').setAttribute('width', percent + '%');
    $('preview-rail').querySelector('circle').setAttribute('cx', percent + '%');
    $('preview-tiles').replaceChildren(...presets.slice(0, 3).map((p, i) => {
      const tile = document.createElement('div'), name = document.createElement('span');
      if (i === chosen) tile.className = 'chosen';
      name.textContent = p.name;
      tile.append(icon(iconOf(p)), name);
      return tile;
    }));
  }

  function draw() {
    const open = editing >= 0;
    $('setup').hidden = open;
    editor.hidden = !open;
    for (const el of form.querySelectorAll('.list')) el.hidden = open;
    if (asText) for (const el of [list, $('add-preset'), $('to-text')]) el.hidden = true;
    $('as-text').hidden = !asText;
    if (!open) drawList();
    drawPhone();
    write();
  }

  // ------------------------------------------------------------ list

  function move(i, by) {
    [presets[i], presets[i + by]] = [presets[i + by], presets[i]];
    chosen = i + by;
    draw();
    const [, up, down] = list.children[chosen].querySelectorAll('button');
    const same = by < 0 ? up : down;
    (same.disabled ? (by < 0 ? down : up) : same).focus();
  }

  // ------------------------------------------------------------ one preset

  const problem = t => { $('editor-problem').textContent = t; $('editor-problem').hidden = !t; };

  function openEditor(i) {
    editing = chosen = i;
    const p = presets[i];
    if (!('isNew' in p)) before = { ...p };
    $('editor-title').textContent = before ? 'Edit preset' : 'New preset';
    $('p-name').value = p.name;
    $('p-bright').value = $('p-bright-n').value = p.brightness;
    $('p-kind').value = p.kelvin ? 'white' : 'color';
    $('p-kelvin').value = $('p-kelvin-n').value = p.kelvin || 2700;
    $('p-kelvin-n').value = p.kelvin || 2700; // also one between the slider's steps
    $('p-colors').value = p.colors;
    editor.querySelector('[data-do=remove]').hidden = presets.length < 2;
    problem('');
    kind();
    draw();
    $('p-name').focus({ preventScroll: true });
    editor.scrollIntoView({ block: 'nearest' });
  }

  function kind() {
    const white = $('p-kind').value === 'white';
    $('p-white').hidden = !white;
    $('p-color').hidden = white;
  }

  // What is typed goes to the draft as far as it makes sense; done() checks all.
  function typed(e) {
    const p = presets[editing], n = Number(e.target.value), whole = Number.isInteger(n);
    switch (e.target.id) {
      case 'p-name': p.name = e.target.value.trim(); break;
      case 'p-bright': case 'p-bright-n':
        if (!whole || n < 1 || n > 100) return;
        p.brightness = n;
        $(e.target.id === 'p-bright' ? 'p-bright-n' : 'p-bright').value = n;
        break;
      case 'p-kelvin': case 'p-kelvin-n':
        if (!whole || n < 2000 || n > 6500) return;
        p.kelvin = n;
        $(e.target.id === 'p-kelvin' ? 'p-kelvin-n' : 'p-kelvin').value = n;
        break;
      case 'p-kind': case 'p-colors':
        kind();
        p.kelvin = $('p-kind').value === 'white' ? Number($('p-kelvin-n').value) : 0;
        p.colors = $('p-colors').value.trim();
    }
    drawPhone();
  }

  function check(p) {
    const length = [...p.name].length, whole = (id, low, high) => {
      const n = Number($(id).value);
      return Number.isInteger(n) && n >= low && n <= high;
    };
    if (length < 1 || length > 20 || p.name.includes('=')) return ['p-name', 'Give the preset a name of 1 to 20 letters, without “=”.'];
    if (presets.some(q => q !== p && q.name.toLowerCase() === p.name.toLowerCase())) return ['p-name', `There is already a preset “${p.name}”. Choose another name.`];
    if (!whole('p-bright-n', 1, 100)) return ['p-bright-n', 'The brightness must be 1 to 100%.'];
    if ($('p-kind').value === 'white') return whole('p-kelvin-n', 2000, 6500) ? null : ['p-kelvin-n', 'The warmth must be 2000 to 6500 K.'];
    const colors = p.colors.toLowerCase().split(/\s+/).filter(Boolean);
    if (colors.length < 1 || colors.length > 6) return ['p-colors', 'Use one to six colors.'];
    const bad = colors.find(c => !words.includes(c) && !/^#[0-9a-f]{6}$/.test(c));
    if (bad) return ['p-colors', `“${bad}” is no color this can use. Take one of the names, or #rrggbb.`];
    p.colors = colors.join(' ');
    return null;
  }

  function close(focus) {
    editing = -1;
    before = null;
    draw();
    const li = list.children[focus];
    (li ? li.querySelector('button') : $('add-preset')).focus();
  }

  const actions = {
    done() {
      const p = presets[editing], wrong = check(p);
      if (wrong) { problem(wrong[1]); $(wrong[0]).focus(); return; }
      if (p.kelvin) p.colors = '';
      delete p.isNew;
      close(editing);
    },
    cancel() {
      const at = editing;
      if (before) presets[at] = before; else presets.splice(at, 1);
      chosen = before ? at : Math.min(1, presets.length - 1);
      close(before ? at : -1);
    },
    remove() {
      const at = editing;
      presets.splice(at, 1);
      chosen = Math.min(1, presets.length - 1);
      close(Math.min(at, presets.length - 1));
    },
  };

  editor.addEventListener('input', typed);
  editor.addEventListener('click', e => {
    const b = e.target.closest('[data-do]');
    if (b) actions[b.dataset.do]();
  });
  editor.addEventListener('keydown', e => {
    if (e.key === 'Enter' && e.target.matches('input, select')) { e.preventDefault(); actions.done(); }
    if (e.key === 'Escape') actions.cancel();
  });
  $('add-preset').addEventListener('click', () => {
    let name = 'New preset';
    for (let n = 2; presets.some(p => p.name.toLowerCase() === name.toLowerCase()); n++) name = 'New preset ' + n;
    before = null;
    presets.push({ name, brightness: 65, kelvin: 3000, colors: '', isNew: true });
    openEditor(presets.length - 1);
    $('p-name').select();
  });
  $('to-text').addEventListener('click', () => { write(); asText = true; draw(); text.focus(); });

  // ------------------------------------------------------------ room

  // Another room needs another script: the old one would change the old room.
  const noRoom = () => { script.disabled = !room.value; };
  room.addEventListener('change', () => {
    script.value = '';
    noRoom();
    $('script-hint').textContent = room.value
      ? 'You changed the room, so Adaptive is disabled. Choose a script that controls only the new room.'
      : 'Without a room the phone has no Lights screen.';
    drawPhone();
  });

  // ------------------------------------------------------------ leaving with changes

  noRoom();
  draw();
  const start = now();
  const dirty = () => 'typed' in form.dataset || now() !== start || (editing >= 0 && !before);

  form.addEventListener('submit', () => { write(); leaving = true; });
  $('discard').addEventListener('click', () => { leaving = true; });
  addEventListener('beforeunload', e => { if (!leaving && dirty()) e.preventDefault(); });
  addEventListener('pageshow', e => { if (e.persisted) leaving = false; });

  document.addEventListener('click', e => {
    const a = e.target.closest('a[href]');
    if (!a || leaving || e.defaultPrevented || e.button || e.ctrlKey || e.metaKey || e.shiftKey || a.hash && a.pathname === location.pathname || !dirty()) return;
    e.preventDefault();
    if (document.getElementById('leave')) return;
    const main = $('content'), ask = $('leaving').content.firstElementChild.cloneNode(true);
    const hidden = [...main.children].filter(c => !c.hidden);
    ask.id = 'leave';
    for (const c of hidden) c.hidden = true;
    main.prepend(ask);
    scrollTo(0, 0);
    ask.querySelector('h1').focus();
    ask.addEventListener('click', ev => {
      if (ev.target.closest('[data-leave]')) { leaving = true; location.href = a.href; }
      if (!ev.target.closest('[data-stay]')) return;
      ask.remove();
      for (const c of hidden) c.hidden = false;
      a.focus();
    });
  });
})();
