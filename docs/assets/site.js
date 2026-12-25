// Everything here is extra. Without it, the pages show the same text, and All topics replaces the search.

// Copy buttons
for (const pre of document.querySelectorAll('article .highlight pre')) {
  if (!navigator.clipboard) break;
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'copy';
  button.textContent = 'Copy';
  const text = pre.textContent.trim();
  button.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(text);
      button.textContent = 'Copied';
    } catch {
      getSelection().selectAllChildren(pre);
      button.textContent = 'Selected';
    }
    setTimeout(() => { button.textContent = 'Copy'; }, 2000);
  });
  button.setAttribute('aria-live', 'polite');
  pre.after(button);
}

// One tab for each system in place of the two headings
const systems = ['windows', 'macos-and-linux'].map(id => document.getElementById(id));
if (systems.every(Boolean)) {
  const list = document.createElement('div');
  list.className = 'tabs';
  list.setAttribute('role', 'tablist');
  list.setAttribute('aria-label', 'Your system');
  systems[0].before(list);
  const tabs = systems.map(heading => {
    const panel = document.createElement('div');
    panel.setAttribute('role', 'tabpanel');
    panel.id = heading.id + '-panel';
    heading.before(panel);
    for (let next = panel.nextSibling; next && (next === heading || !/^H[23]$/.test(next.nodeName)); next = panel.nextSibling) panel.append(next);
    const tab = document.createElement('button');
    tab.type = 'button';
    tab.id = heading.id + '-tab';
    tab.textContent = heading.textContent;
    tab.setAttribute('role', 'tab');
    tab.setAttribute('aria-controls', panel.id);
    panel.setAttribute('aria-labelledby', tab.id);
    heading.className = 'unseen';
    heading.firstChild.tabIndex = -1;
    list.append(tab);
    return { tab, panel, heading };
  });
  const choose = chosen => {
    for (const t of tabs) {
      t.tab.setAttribute('aria-selected', t === chosen);
      t.tab.tabIndex = t === chosen ? 0 : -1;
      t.panel.hidden = t !== chosen;
    }
  };
  for (const [i, t] of tabs.entries()) {
    t.tab.addEventListener('click', () => choose(t));
    t.tab.addEventListener('keydown', e => {
      if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
      choose(tabs[1 - i]);
      tabs[1 - i].tab.focus();
    });
  }
  const fromAddress = () => {
    const t = tabs.find(t => '#' + t.heading.id === location.hash);
    if (!t) return false;
    choose(t);
    list.scrollIntoView();
    return true;
  };
  if (!fromAddress()) choose(tabs[/Mac OS X|Linux(?!.*Android)/.test(navigator.userAgent) && !/Mobile/.test(navigator.userAgent) ? 1 : 0]);
  addEventListener('hashchange', fromAddress);
}

// The menu on a phone stays open when a link leads to the same page
const menu = document.getElementById('menu');
menu.addEventListener('click', e => {
  if (e.target.closest('a') && menu.matches(':popover-open')) menu.hidePopover();
});

// Search: reads the pages of the menu when someone starts to search
const form = document.querySelector('.search');
const input = form.querySelector('input');
const count = form.querySelector('.count');
const results = form.querySelector('.results');
const pages = document.querySelector('.pages');
form.hidden = false;

let sections;
const read = () => sections ??= Promise.all([...pages.querySelectorAll(':scope > li > a')].slice(0, -1).map(async link => {
  const answer = await fetch(link.href);
  if (!answer.ok) throw new Error(answer.status);
  const doc = new DOMParser().parseFromString(await answer.text(), 'text/html');
  const found = [];
  for (const part of doc.querySelector('article').children) {
    if (part.matches('figure')) continue;
    if (part.matches('h1, h2')) {
      const top = part.matches('h1');
      found.push({ title: top ? link.textContent : part.textContent, page: top ? '' : link.textContent, href: link.href + (top ? '' : '#' + part.id), text: '' });
    } else {
      // a space between the cells of a table and between list items
      for (const block of part.querySelectorAll('td, th, li, p')) block.append(' ');
      found.at(-1).text += part.textContent + ' ';
    }
  }
  return found;
})).then(all => all.flat()).catch(error => {
  sections = undefined;
  throw error;
});

const search = async () => {
  const typed = input.value;
  const words = plain(typed).split(/\s+/).filter(Boolean);
  pages.hidden = words.length > 0;
  results.replaceChildren();
  count.textContent = '';
  if (!words.length) return;
  let all;
  try {
    all = await read();
  } catch {
    pages.hidden = false;
    count.textContent = 'The search did not load. Check your connection.';
    return;
  }
  if (input.value !== typed) return;
  const score = s => words.filter(w => plain(s.title).includes(w)).length;
  const hits = all.filter(s => words.every(w => plain(s.title + ' ' + s.text).includes(w))).sort((a, b) => score(b) - score(a));
  count.textContent = hits.length ? hits.length + (hits.length === 1 ? ' result' : ' results') : 'Nothing found. Try another word.';
  for (const hit of hits) {
    const link = document.createElement('a');
    link.href = hit.href;
    const title = document.createElement('b');
    title.textContent = hit.title;
    const text = hit.text.replace(/\s+/g, ' ').trim();
    const at = Math.max(plain(text).indexOf(words.find(w => plain(text).includes(w)) ?? ''), 0);
    const from = at < 30 ? 0 : text.lastIndexOf(' ', at - 20) + 1;
    const about = document.createElement('span');
    about.textContent = (hit.page && hit.page + ': ') + (from ? '… ' : '') + text.slice(from, from + 90) + (text.length > from + 90 ? ' …' : '');
    link.append(title, about);
    const item = document.createElement('li');
    item.append(link);
    results.append(item);
  }
};
// the pages have curly quotes and people type straight ones
function plain(text) { return text.toLowerCase().replace(/[‘’]/g, "'").replace(/[“”]/g, '"'); }

input.addEventListener('focus', () => read().catch(() => {}));
input.addEventListener('input', search);
form.addEventListener('submit', e => {
  e.preventDefault();
  results.querySelector('a')?.click();
});
results.addEventListener('click', e => {
  if (e.target.closest('a')) {
    input.value = '';
    search();
  }
});
