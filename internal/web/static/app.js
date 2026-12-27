'use strict';
// The page works without this. What it adds: the live status, answers that take
// a while without leaving the page, and pours without a reload. It never sends a
// form by itself and never sends one twice.

const $ = (selector, from = document) => from.querySelector(selector);
const all = (selector, from = document) => [...from.querySelectorAll(selector)];

// A notice belongs to the visit it came with: a reload must not repeat it.
const here = new URL(location);
if (here.searchParams.has('n')) {
  for (const name of ['n', 'a', 'b', 'c']) here.searchParams.delete(name);
  history.replaceState(null, '', here);
}

// Status

const card = $('#status');
let stream, retry, silence;

function show(status) {
  clearTimeout(silence);
  silence = setTimeout(lost, 25000); // the Pi speaks every 10 s
  card.classList.remove('is-old', 'is-lost');
  $('.lost', card).hidden = true;
  card.dataset.tone = status.tone;
  for (const el of all('[data-bind]', card)) {
    const text = status[el.dataset.bind];
    if (el.getAttribute('aria-busy') === 'true') continue;
    if (el.textContent !== text) el.textContent = text;
    if (el.tagName !== 'BUTTON') el.hidden = !text;
  }
  for (const el of all('[data-show]', card)) el.hidden = !status[el.dataset.show];
  if (card.dataset.dial !== status.dial) {
    card.dataset.dial = status.dial;
    refresh();
  }
}

// lost says that the state is not known, in place of one that may be old.
function lost() {
  card.classList.add('is-lost');
  $('.lost', card).hidden = false;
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

// refresh brings the dial up to date when somebody else has written it.
async function refresh() {
  const dial = $('#dial');
  if (!dial || $('details[open]', dial)) return;
  try {
    const page = new DOMParser().parseFromString(await (await fetch('/')).text(), 'text/html');
    const next = $('#dial', page);
    if (next) dial.replaceWith(next);
  } catch { /* the status says so */ }
}

if (card) {
  listen();
  // A browser opens six connections to one place at most, so a tab nobody looks
  // at gives its own back.
  document.addEventListener('visibilitychange', () => {
    card.classList.add('is-old');
    if (document.hidden) hush(); else listen();
  });
}

// A page out of the browser's memory shows what was, and its token may be used.
addEventListener('pageshow', e => {
  if (e.persisted && $('[data-fresh]')) location.reload();
});

// Coming back to the list, or changing something in it, keeps the place. News at
// the top goes first.
if ($('main.home')) {
  if (/ok|off/.test(card.dataset.tone) && $('[data-bind=brew]').hidden && !$('main.home [role=alert]:not([hidden])')) scrollTo(0, sessionStorage.getItem('place') || 0);
  addEventListener('pagehide', () => sessionStorage.setItem('place', scrollY));
}

// Forms

let latest; // the one whose answer decides where to go

function say(form, text) {
  let el = $('.failed', form);
  if (!el) {
    el = document.createElement('p');
    el.className = 'error failed';
    el.setAttribute('role', 'alert');
    form.append(el);
  }
  el.textContent = text;
}

document.addEventListener('submit', async e => {
  const form = e.target;
  clean = true;
  if (!('wait' in form.dataset)) return;
  e.preventDefault();
  if (form.dataset.sent) return;
  const button = e.submitter || $('button', form);
  const body = new URLSearchParams(new FormData(form, e.submitter));
  const text = button.textContent;
  form.dataset.sent = 'yes';
  latest = form;
  button.setAttribute('aria-busy', 'true');
  button.textContent = form.dataset.wait;
  if ($('.failed', form)) $('.failed', form).remove();
  if (form.action.endsWith('/brew')) scrollTo({top: 0});
  try {
    const answer = await fetch(form.action, {method: 'POST', body, headers: {Accept: 'application/json'}});
    const {location: to} = await answer.json();
    if (latest === form) location.assign(to);
  } catch {
    say(form, form.dataset.lost || 'The Pi didn’t answer. Reload the page to see where things stand.');
  }
  delete form.dataset.sent;
  button.removeAttribute('aria-busy');
  button.textContent = text;
});

for (const form of all('[data-auto]')) form.addEventListener('change', () => form.requestSubmit());

// Editor

const recipe = $('#recipe');
let clean = true;

function count() {
  const water = all('[name$=".volume"]', recipe).reduce((sum, el) => sum + (parseInt(el.value, 10) || 0), 0);
  const dose = parseFloat($('[name=dose]', recipe).value.replace(',', '.'));
  $('#total').textContent = water + ' ml' + (dose > 0 && water > 0 ? ' · 1:' + (water / dose).toFixed(1) : '');
}

function number() {
  const pours = all('.pour', recipe);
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

function touched() {
  clean = false;
  const actions = $('#actions'); // they are about the recipe as it is saved
  if (actions) actions.hidden = true;
}

if (recipe) {
  recipe.addEventListener('input', () => { touched(); count(); });
  recipe.addEventListener('click', e => {
    const button = e.target.closest('[name=do]');
    if (!button) return;
    e.preventDefault();
    if (button.value === 'add') {
      const last = all('.pour', recipe).at(-1);
      const pour = last.cloneNode(true);
      all('select', last).forEach((el, i) => { all('select', pour)[i].value = el.value; });
      all('.error', pour).forEach(el => el.remove());
      all('[aria-invalid]', pour).forEach(el => { el.removeAttribute('aria-invalid'); el.removeAttribute('aria-describedby'); });
      last.after(pour);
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
