'use strict';
// The page works without this. What it adds: the live status, answers that take
// a while without leaving the page, and pours without a reload. It never sends a
// form by itself and never sends one twice.

const $ = (selector, from = document) => from.querySelector(selector);
const all = (selector, from = document) => [...from.querySelectorAll(selector)];

// What is only there for a browser without script. Hiding the Cancel is safe from
// here on: this script shows it as soon as a brew is sent.
for (const el of all('[data-unscripted]')) {
  el.hidden = el.dataset.unscripted !== 'true';
  delete el.dataset.unscripted;
}
// The editor's Cancel sends what was typed along. Script leaves that where it is.
for (const el of all('.stop button')) for (const a of ['form', 'formaction']) el.removeAttribute(a);

// A notice belongs to the visit it came with: a reload must not repeat it.
const here = new URL(location);
if (here.searchParams.has('n')) {
  for (const name of ['n', 'a', 'b', 'c']) here.searchParams.delete(name);
  history.replaceState(null, '', here);
}

// Status

const card = $('#status');
const wide = matchMedia('(min-width: 900px)'); // the card has a Cancel of its own
let stream, retry, silence;
let last = {}; // what the Pi said last
let over; // when to stop saying that a brew was cancelled, should the Pi fall silent
let heard; // called with the next status
let sent; // the status of a brew that was sent and is not answered
const cancels = new Set(); // what gives up each Cancel that was sent and is not answered

function show(status) {
  last = status;
  heard?.();
  clearTimeout(over);
  if (status.cancelled) over = setTimeout(() => { last = {...last, cancelled: ''}; paint(); }, 7000);
  clearTimeout(silence);
  silence = setTimeout(lost, 25000); // the Pi speaks every 10 s
  // With nothing left to cancel, an answer that is missing is not waited for: it
  // would keep the next brew's Cancel from being tapped.
  if (!status.cancel && !sent) for (const giveUp of cancels) giveUp();
  if (card) {
    card.classList.remove('is-old', 'is-lost');
    $('.lost', card).hidden = true;
  }
  paint();
  if (card && status.dial !== undefined && card.dataset.dial !== status.dial) {
    card.dataset.dial = status.dial;
    refresh();
  }
}

// paint puts the status on the page. What was said before the Pi knew of a brew
// does not take its Cancel away.
function paint() {
  const status = sent && !last.cancel && !last.cancelled ? {...last, ...sent} : last;
  if (card) card.dataset.tone = status.tone;
  for (const el of all('[data-bind]')) {
    const text = status[el.dataset.bind] || '';
    if (el.getAttribute('aria-busy') === 'true') continue;
    if (el.textContent !== text) el.textContent = text;
    if (el.tagName !== 'BUTTON') el.hidden = !text;
  }
  for (const el of all('[data-show]')) el.hidden = !el.dataset.show.split(' ').some(name => status[name]);
  const word = status.cancelled || '';
  if ($('#heard').textContent !== word) $('#heard').textContent = word;
  if (!status.cancel) for (const el of all('[action="/cancel"] .failed')) el.remove();
  pose(status);
}

// pose has the confirm step ask only while the machine can brew. When it can
// again, the question comes anew from the Pi, with the recipe as it is then.
async function pose({ready, free}) {
  const step = $('#confirm');
  if (!step || step.dataset.ready === String(ready) && step.dataset.free === String(free)) return;
  step.dataset.ready = ready;
  step.dataset.free = free;
  if (!ready) $('.consent', step)?.remove();
  if (!free) step.hidden = true;
  if (!free || sent) return;
  const next = await part('#confirm');
  if (!step.isConnected || step.dataset.ready !== String(ready) || step.dataset.free !== String(free)) return;
  if (next) {
    step.replaceWith(next);
    asked = performance.now();
  } else {
    step.dataset.ready = ''; // the next status tries again
  }
}

// lost says that the state is not known, in place of one that may be old.
function lost() {
  if (card) {
    card.classList.add('is-lost');
    $('.lost', card).hidden = false;
  }
  for (const el of all('.stop [data-bind=state]')) el.textContent = 'Can’t reach the Pi';
  for (const el of all('.stop [data-show=name]')) el.hidden = true;
  listen(3000);
}

function listen(wait = 0) {
  hush();
  retry = setTimeout(() => {
    stream = new EventSource('/events');
    silence = setTimeout(lost, 10000);
    stream.onmessage = e => show(JSON.parse(e.data));
    stream.onerror = ask;
  }, wait);
}

function hush() {
  clearTimeout(retry);
  clearTimeout(silence);
  if (stream) stream.close();
}

// fresh has the Pi say at once how things stand, and waits for that.
function fresh() {
  const told = new Promise(done => { heard = done; setTimeout(done, 5000); });
  listen();
  return told;
}

// ask is for a stream that was refused, because too many are open, or broke.
async function ask() {
  hush();
  try {
    const answer = await fetch('/api/status', {signal: AbortSignal.timeout(8000)});
    if (!answer.ok) throw new Error(answer.status);
    show(await answer.json());
    if (!document.hidden) listen(3000);
  } catch {
    if (!document.hidden) lost();
  }
}

// part gets one part of this page as it is now.
async function part(selector) {
  try {
    const answer = await fetch(location.pathname, {signal: AbortSignal.timeout(15000)});
    return $(selector, new DOMParser().parseFromString(await answer.text(), 'text/html'));
  } catch { /* the status says so */ }
}

// refresh brings the list with the dials up to date when somebody else has written them.
async function refresh() {
  if (!$('#dial')) return;
  const next = await part('#dial');
  if (!next || !$('#dial')) return;
  $('#dial').replaceWith(next);
  paint();
}

listen();
// A browser opens six connections to one place at most, so a tab nobody looks at
// gives its own back.
document.addEventListener('visibilitychange', () => {
  card?.classList.add('is-old');
  if (document.hidden) hush(); else listen();
});

// A page out of the browser's memory shows what was, and its token may be used.
addEventListener('pageshow', e => {
  if (e.persisted && $('[data-fresh], [data-sent]')) location.reload();
});

// Coming back to the list, or changing something in it, keeps the place. News at
// the top goes first.
if ($('main.home')) {
  if (/ok|off/.test(card.dataset.tone) && $('[data-bind=brew]').hidden && !$('main.home [role=alert]:not([hidden])')) scrollTo(0, sessionStorage.getItem('place') || 0);
  addEventListener('pagehide', () => sessionStorage.setItem('place', scrollY));
}

// Brews

// A brew that runs grows on its page. When it is over the page comes anew, with
// what is asked about it then.
if ($('#live[data-live]')) {
  const grow = setInterval(async () => {
    if (document.hidden) return;
    const next = await part('#live');
    if (!next) return;
    if (!('live' in next.dataset)) {
      clearInterval(grow);
      location.reload();
      return;
    }
    $('#live').replaceWith(next);
    readings();
  }, 5000);
}

// readings has the chart say what was weighed at the time under the pointer, and
// otherwise at the end.
function readings() {
  const figure = $('.chart');
  if (!figure) return;
  const points = JSON.parse(figure.dataset.points), end = Number(figure.dataset.seconds);
  const plot = $('.plot', figure), cross = $('.cross', figure);
  const weights = i => [1, 2].map(n => {
    for (let k = i; k >= 0; k--) if (points[k][n] !== null) return Math.round(points[k][n]) + ' g';
    return '';
  });
  const tell = i => {
    const seconds = Math.round(points[i][0]);
    [$('[data-read=water]', figure).textContent, $('[data-read=cup]', figure).textContent] = weights(i);
    $('[data-read=time]', figure).textContent = Math.floor(seconds / 60) + ':' + String(seconds % 60).padStart(2, '0');
  };
  const leave = () => {
    cross.setAttribute('visibility', 'hidden');
    tell(points.length - 1);
    $('[data-read=time]', figure).textContent = '';
  };
  const point = e => {
    const box = plot.getBoundingClientRect();
    const at = Math.min(Math.max((e.clientX - box.left) / box.width, 0), 1) * end;
    let i = points.findIndex(p => p[0] >= at);
    if (i < 0) i = points.length - 1;
    if (i > 0 && at - points[i - 1][0] < points[i][0] - at) i--;
    const x = points[i][0] / end * 100 + '%';
    cross.setAttribute('x1', x);
    cross.setAttribute('x2', x);
    cross.setAttribute('visibility', 'visible');
    tell(i);
  };
  plot.addEventListener('pointermove', point);
  plot.addEventListener('pointerdown', point);
  plot.addEventListener('pointerleave', leave);
  leave();
}
readings();

// Save is there once there is a note to save.
for (const form of all('[data-note]')) {
  const note = $('textarea', form), keep = $('.keep', form), was = note.value;
  let sending = false;
  const offerNote = () => { keep.hidden = note.value === was; };
  offerNote();
  note.addEventListener('input', offerNote);
  form.addEventListener('submit', () => { sending = true; });
  addEventListener('beforeunload', e => { if (!sending && note.value !== was) e.preventDefault(); });
}

// Forms

let latest; // the one whose answer decides where to go
let asked = performance.now(); // when the question before a brew came on the page

// placeFor is where a form's failures are told: in it, or where it says.
function placeFor(form) {
  if (form.dataset.say) return document.getElementById(form.dataset.say);
  let el = $('.failed', form);
  if (!el) {
    el = document.createElement('p');
    el.className = 'error failed';
    el.setAttribute('role', 'alert');
    el.hidden = true;
    form.append(el);
  }
  return el;
}

function say(form, text) {
  const el = placeFor(form);
  el.textContent = text;
  el.hidden = !text;
}

async function post(form, body, stop) {
  setTimeout(() => stop.abort(), (form.dataset.limit || 30) * 1000);
  const answer = await fetch(form.action, {
    method: 'POST', body, headers: {Accept: 'application/json'}, signal: stop.signal,
  });
  const text = await answer.text();
  if ((answer.headers.get('Content-Type') || '').startsWith('application/json')) return JSON.parse(text);
  const notice = $('.notice p', new DOMParser().parseFromString(text, 'text/html'));
  return {refused: notice ? notice.textContent : 'The Pi refused that.'};
}

document.addEventListener('submit', async e => {
  const form = e.target;
  if (!('wait' in form.dataset)) return;
  e.preventDefault();
  if (form.dataset.sent) return;
  const stay = 'stay' in form.dataset, brew = form.matches('.consent');
  // The second half of a double tap, or a tap meant for what was there before,
  // is not an answer to a question nobody can have read yet. The Pi refuses one
  // too (tooSoon).
  if (brew && performance.now() - asked < 600) return;
  const button = e.submitter || $('button', form);
  const body = new URLSearchParams(new FormData(form, e.submitter));
  const text = button.textContent, label = $('[data-busy]', form);
  const before = label?.textContent;
  const buttons = [...form.elements].filter(el => el.tagName === 'BUTTON');

  const wait = on => {
    if (on) form.dataset.sent = 'yes'; else delete form.dataset.sent;
    for (const el of buttons) el.disabled = on;
    if (on) button.setAttribute('aria-busy', 'true'); else button.removeAttribute('aria-busy');
    if (label) label.textContent = on ? form.dataset.wait.replace('$', text) : before;
    else button.textContent = on ? form.dataset.wait : text;
  };
  wait(true);
  say(form, '');
  if (!stay || sent) latest = form; // a Cancel after a brew was sent keeps this page
  if (brew) {
    // Cancel is there now, not when the Pi has said so.
    const name = $('.big-name')?.textContent || '';
    sent = {
      tone: 'busy', headline: 'Starting the brew', state: 'Starting the brew', detail: 'This can take up to 40 seconds.', brew: name, name,
      outcome: '', weights: '', note: '', cancelled: '', cancel: true, ready: false, free: false, release: false, acquire: '',
    };
    paint();
    scrollTo({top: 0});
  }

  let failure, settled = false;
  const stop = new AbortController();
  const giveUp = () => { settled = true; stop.abort(); };
  if (stay) cancels.add(giveUp);
  try {
    const {location: to, text: said, refused} = await post(form, body, stop);
    cancels.delete(giveUp);
    if (to && !stay) {
      if (latest !== form) { // Cancel came after it
        sent = undefined;
        listen();
        return;
      }
      if (form === recipe) clean = true;
      if (!clean) wait(false); // he may want to stay with what he typed
      location.assign(to);
      return;
    }
    failure = refused || said || '';
    if (stay) {
      // What takes Cancel's place comes with the status. Until then it stays off.
      await fresh();
      // On a phone the card may be off the screen, and the bar never is.
      if (card && wide.matches && all('.says p:not([hidden])', card).some(p => p.textContent === failure)) failure = '';
    }
  } catch {
    failure = settled ? '' : form.dataset.lost || 'The Pi didn’t answer. Reload the page to see where things stand.';
  }
  cancels.delete(giveUp);
  if (latest === form) latest = undefined;
  if (brew) {
    // This form is never sent again. The question comes back, as a new one, when
    // the Pi says that the machine is ready.
    sent = undefined;
    say(form, failure);
    listen(); // for what is the case now
    return;
  }
  wait(false);
  say(form, failure);
});

for (const form of all('[data-auto]')) form.addEventListener('change', () => form.requestSubmit());

// Editor

const recipe = $('#recipe');
let clean = !recipe || !('unsaved' in recipe.dataset);

function count() {
  const water = all('.pour:not(.bypass) [name$=".volume"]', recipe).reduce((sum, el) => sum + (parseInt(el.value, 10) || 0), 0);
  const bypass = parseInt($('[name="bypass.volume"]', recipe).value, 10) || 0;
  const dose = parseFloat($('[name=dose]', recipe).value.replace(',', '.'));
  $('#total').textContent = water + ' ml' + (dose > 0 && water > 0 ? ' · ratio 1:' + (water / dose).toFixed(1).replace('.0', '') : '') + (bypass > 0 ? ' · + ' + bypass + ' ml bypass' : '');
}

function number() {
  const pours = all('.pour:not(.bypass)', recipe);
  pours.forEach((pour, i) => {
    $('legend', pour).textContent = 'Pour ' + (i + 1);
    $('.remove', pour).value = 'remove:' + i;
    $('.remove', pour).hidden = pours.length === 1;
    for (const el of all('[name^="pours["], .error', pour)) {
      for (const a of ['name', 'id', 'aria-describedby']) {
        const was = el.getAttribute(a);
        if (was) el.setAttribute(a, was.replace(/pours\[\d+\]/, 'pours[' + i + ']'));
      }
    }
  });
  count();
}

// offer has Save in the page once there is something to save, and until then what
// is about the recipe as it is saved.
function offer() {
  const actions = $('#actions');
  if (!actions) return; // a new recipe, or one with changes from before
  actions.hidden = !clean;
  $('#save').hidden = clean;
}

// bypass opens or closes the row for bypass water.
function bypass(on) {
  const row = $('#bypass');
  if (!on) {
    all('input', row).forEach(el => { el.value = ''; el.removeAttribute('aria-invalid'); el.removeAttribute('aria-describedby'); });
    all('.error', row).forEach(el => el.remove());
  }
  row.hidden = !on;
  $('#add-bypass').hidden = on;
  $('[name=bypass]', row).value = on ? 'open' : '';
  $(on ? '[name="bypass.volume"]' : '#add-bypass').focus();
  count();
}

function touched() {
  clean = false;
  offer();
}

if (recipe) {
  offer();
  recipe.addEventListener('input', () => { touched(); count(); });
  recipe.addEventListener('click', e => {
    const button = e.target.closest('[name=do]');
    if (!button) return;
    e.preventDefault();
    if (button.value.endsWith('bypass')) {
      bypass(button.value === 'bypass');
    } else if (button.value === 'add') {
      const pours = all('.pour:not(.bypass)', recipe), was = pours[pours.length - 1];
      const pour = was.cloneNode(true);
      all('select', was).forEach((el, i) => { all('select', pour)[i].value = el.value; });
      all('.error, .warning, [name$=".from"]', pour).forEach(el => el.remove());
      all('[aria-invalid]', pour).forEach(el => { el.removeAttribute('aria-invalid'); el.removeAttribute('aria-describedby'); });
      was.after(pour);
      number();
      $('input', pour).focus();
    } else {
      button.closest('.pour').remove();
      number();
    }
    touched();
  });
  addEventListener('beforeunload', e => { if (!clean) e.preventDefault(); });
}

// A menu closes like one.
const menu = $('.menu');
if (menu) {
  document.addEventListener('click', e => { if (!menu.contains(e.target)) menu.open = false; });
  menu.addEventListener('keydown', e => {
    if (e.key !== 'Escape' || !menu.open) return;
    menu.open = false;
    $('summary', menu).focus();
  });
}
