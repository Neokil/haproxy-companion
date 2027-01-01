'use strict';
// The draft lives in this page. The server turns form edits into new text, so
// the service list and the raw editor always work on the same draft.
const $ = id => document.getElementById(id);
let live = '', version = '', draft = '', overview = {entrances: [], services: []}, health = {};

function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}
const button = (text, onclick, className = '') => el('button', {type: 'button', textContent: text, onclick, className});

async function api(path, body) {
  const res = await fetch(path, {
    method: body === undefined ? 'GET' : 'POST', cache: 'no-store',
    headers: {'X-Requested-With': 'haproxy-companion', 'Content-Type': 'application/json'},
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({error: 'HTTP ' + res.status}));
  if (!res.ok) throw Object.assign(new Error(data.error), {status: res.status});
  return data;
}

function show(box, error, text) {
  box.hidden = false;
  box.className = 'notice' + (error ? ' error' : '');
  box.replaceChildren(text ?? error.message);
  if (error?.status === 401) {
    box.append(' ', el('a', {href: '/auth/login', target: '_blank', textContent: 'Sign in in a new tab'}), ', then try again here. Your changes are kept.');
  }
}
const notify = text => show($('notice'), null, text);
const warn = error => show($('notice'), error);
const clearNotice = () => { $('notice').hidden = true; };

function setDraft(d) {
  draft = d.content;
  overview = d.overview;
  render();
}
const edit = async change => setDraft(await api('/api/config/edit', {content: draft, edit: change}));
const attempt = async action => { clearNotice(); try { await action(); } catch (e) { warn(e); } };

async function load() {
  const d = await api('/api/config');
  live = d.content;
  version = d.version;
  $('user').textContent = d.user;
  setDraft(d);
}

function table(headings, rows) {
  return el('div', {className: 'scroll'}, el('table', {},
    el('thead', {}, el('tr', {}, ...headings.map(h => el('th', {textContent: h})))),
    el('tbody', {}, ...rows.map(r => el('tr', {}, ...r.map(c => el('td', {}, c)))))));
}
const empty = text => el('p', {className: 'sub', textContent: text});

const icons = {
  edit: 'M4 20h4L19 9l-4-4L4 16zM13 7l4 4',
  delete: 'M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 11v5M14 11v5',
};
function iconButton(icon, label, onclick) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg'), path = document.createElementNS(svg.namespaceURI, 'path');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  path.setAttribute('d', icons[icon]);
  svg.append(path);
  return el('button', {type: 'button', className: 'icon' + (icon === 'delete' ? ' danger' : ''), title: label, ariaLabel: label, onclick}, svg);
}
let tips = 0;
function tip(label, text) {
  const id = 'tip' + ++tips, b = el('button', {type: 'button', textContent: '?', ariaLabel: label});
  b.setAttribute('aria-describedby', id);
  return el('span', {className: 'tip'}, b, el('span', {id, role: 'tooltip', textContent: text}));
}
const incomingTip = () => tip('About incoming addresses', `The address people open, for example app.example.com.

Wildcards are supported: *.example.com matches every name below example.com, such as app.example.com and a.b.example.com, but not example.com itself.

An exact name always wins over a wildcard.`);

const entrance = name => overview.entrances.find(e => e.name === name) ?? {ports: [], tls: false, web: false};
function incoming(host, e) {
  const ports = e.ports.length ? e.ports : ['?'];
  // Other ports are often behind another proxy, so don't guess their scheme.
  const scheme = ports.length > 1 || !e.web ? '' : ports[0] === '443' && e.tls ? 'https://' : ports[0] === '80' ? 'http://' : '';
  return scheme + host + ':' + ports.join(', :');
}
const outgoing = s => s.web ? s.target.split(', ').map(t => t.includes('://') ? t : 'http://' + t).join('\n') : s.target;

function state(s) {
  let text = 'Up', dot = 'up';
  if (!s.targets) [text, dot] = ['—', ''];
  else if (!s.enabled) [text, dot] = ['Off', ''];
  else if (!(s.backend in health)) [text, dot] = ['Not live yet', ''];
  else if (!s.health) [text, dot] = ['Not checked', ''];
  else if (!/^(UP|OPEN|no check)/.test(health[s.backend])) [text, dot] = ['Down', 'down'];
  return el('span', {className: 'state'}, dot ? el('span', {className: 'dot ' + dot}) : '', text);
}

function renderServices() {
  const rows = overview.services.map(s => {
    const e = entrance(s.frontend), name = s.hosts[0] ?? s.backend;
    const tags = [s.lanOnly && 'LAN only', s.blocked.length && s.blocked.length + ' blocked URL' + (s.blocked.length > 1 ? 's' : ''), !s.byHost && !s.advanced && s.web && 'everything else'].filter(Boolean);
    const from = s.advanced ? [el('code', {textContent: s.advanced})]
      : s.byHost ? s.hosts.map(h => el('div', {textContent: incoming(h, e)})) : [el('div', {textContent: incoming('', e)})];
    return el('tr', {className: s.enabled ? '' : 'off'},
      el('td', {}, ...from, ...tags.map(t => el('span', {className: 'tag', textContent: t}))),
      el('td', {style: 'white-space:pre-line', textContent: s.targets ? outgoing(s) : 'Answered by HAProxy'}),
      el('td', {}, state(s)),
      el('td', {}, ...(s.advanced
        ? [button('Open file', () => openTab('raw'))]
        : [iconButton('edit', 'Edit ' + name, () => serviceDialog(s)), iconButton('delete', 'Delete ' + name, () => remove(s, name))])));
  });
  $('services').replaceChildren(el('div', {className: 'panel'},
    el('div', {className: 'title'}, el('h2', {textContent: 'Services'}), button('Add service', () => serviceDialog(), 'primary')),
    rows.length ? el('table', {className: 'services'},
      el('thead', {}, el('tr', {}, el('th', {}, 'Incoming', incomingTip()), el('th', {textContent: 'Outgoing'}), el('th', {textContent: 'Status'}), el('th', {ariaLabel: 'Actions'}))),
      el('tbody', {}, ...rows)) : empty('No services yet.')));
}

const remove = (s, name) => attempt(async () => {
  await edit({action: 'delete', frontend: s.frontend, service: {backend: s.backend, byHost: s.byHost}});
  notify(name + ' is removed from your draft. Apply to make it live.');
});

// The dashboard's statistics tell which services are up.
async function refreshHealth() {
  try {
    const d = await api('/api/stats?range=1h');
    health = Object.fromEntries(d.routes.filter(r => r.status !== 'Removed').map(r => [r.name, r.status]));
    // Don't close a tooltip or move the focus while someone is using the table.
    if (!$('services').contains(document.activeElement)) renderServices();
  } catch { /* the status just stays as it is */ }
}

async function renderBackups() {
  const names = await api('/api/config/backups');
  $('backups').replaceChildren(el('div', {className: 'panel'},
    el('div', {className: 'title'}, el('div', {}, el('h2', {textContent: 'Backups'}),
      el('span', {className: 'sub', textContent: 'Saved before every change. Loading one only changes your draft, so you can review it first.'}))),
    names.length ? table(['Saved', ''], names.map(n => {
      const t = n.match(/(\d{4})(\d\d)(\d\d)-(\d\d)(\d\d)(\d\d)/);
      return [`${t[1]}-${t[2]}-${t[3]} ${t[4]}:${t[5]}:${t[6]}`, button('Load into draft', () => attempt(async () => {
        const b = await api('/api/config/backups/' + encodeURIComponent(n));
        setDraft(await api('/api/config/edit', {content: b.content, edit: {}}));
        notify('Backup loaded. Apply to make it live.');
      }))];
    })) : empty('No backups yet.')));
}

function render() {
  renderServices();
  if ($('text').value !== draft) $('text').value = draft;
  $('bar').hidden = draft === live;
}

// syncText takes over what was typed in the raw editor.
async function syncText() {
  // Text areas always use \n, so only compare against the same form.
  const text = $('text').value;
  if (text !== draft.replaceAll('\r\n', '\n')) setDraft(await api('/api/config/edit', {content: text, edit: {}}));
}

const openTab = name => attempt(async () => {
  await syncText();
  if (name === 'backups') await renderBackups();
  for (const b of document.querySelectorAll('[data-tab]')) {
    b.setAttribute('aria-pressed', String(b.dataset.tab === name));
    $(b.dataset.tab).hidden = b.dataset.tab !== name;
  }
});

// dialog shows a form; submit may throw to keep it open with a message.
function dialog(title, fields, action, submit) {
  const box = $('dialog'), notice = el('div', {hidden: true}), ok = el('button', {type: 'submit', textContent: action, className: 'primary'});
  const form = el('form', {}, el('h2', {id: 'dialogTitle', textContent: title}), ...fields, notice,
    el('div', {className: 'actions'}, button('Cancel', () => box.close()), ok));
  form.onsubmit = async e => {
    e.preventDefault();
    ok.disabled = true;
    notice.hidden = true;
    try { await submit(); clearNotice(); box.close(); } catch (err) { show(notice, err); }
    ok.disabled = false;
  };
  box.setAttribute('aria-labelledby', 'dialogTitle');
  box.replaceChildren(form);
  box.showModal();
  return ok;
}

function field(label, hint, input, help = '') {
  input.id ||= 'field' + ++tips;
  return el('div', {}, el('label', {htmlFor: input.id, textContent: label}), help, input, hint ? el('p', {className: 'sub hint', textContent: hint}) : '');
}
function toggle(label, hint, checked) {
  const input = el('input', {type: 'checkbox', checked});
  return [input, el('label', {className: 'switch'}, input, el('span', {}, label, el('span', {className: 'sub', textContent: hint})))];
}

function serviceDialog(s) {
  const isNew = !s;
  s ??= {hosts: [], byHost: true, target: '', enabled: true, health: true, healthPath: '', lanOnly: false, blocked: [], web: true, targets: 1};
  const hosts = el('textarea', {value: s.hosts.join('\n'), rows: Math.max(2, s.hosts.length), placeholder: 'app.example.com', required: true, spellcheck: false, autofocus: true});
  const doors = overview.entrances.filter(e => e.acceptsHosts && (isNew || e.web === s.web));
  const label = e => ':' + e.ports.join(', :') + (e.tls ? ' (HTTPS)' : '');
  const port = el('select', {}, ...doors.map(e => el('option', {value: e.name,
    textContent: label(e) + (doors.some(o => o !== e && label(o) === label(e)) ? ' · ' + e.name : '')})));
  port.value = s.frontend ?? (doors.find(e => e.tls) ?? doors[0])?.name ?? '';
  const target = el('input', {value: s.target, placeholder: '192.0.2.10:8080', required: true, disabled: s.targets !== 1});
  const name = el('input', {placeholder: 'from the address', maxLength: 60});
  const [enabled, enabledRow] = toggle('Active', 'When off, visitors get an error and nothing reaches the target.', s.enabled);
  const [lanOnly, lanRow] = toggle('LAN only', 'Only private addresses get in. Requests through Cloudflare are refused.', s.lanOnly);
  const [health_, healthRow] = toggle('Health check', 'Stop sending requests when the target does not respond.', s.health);
  const healthPath = el('input', {value: s.healthPath, placeholder: '/health'});
  const blocked = el('textarea', {value: s.blocked.join('\n'), rows: 3, placeholder: '/admin/*', spellcheck: false});
  const healthField = field('Path to check', 'Optional. It must answer without an error. Empty only checks the connection.', healthPath);
  const sync = () => { healthField.hidden = !health_.checked || !s.web; };
  health_.onchange = sync;
  sync();
  const lines = box => box.value.split('\n').map(t => t.trim()).filter(Boolean);
  dialog(isNew ? 'Add service' : 'Edit ' + (s.hosts[0] ?? s.backend), [
    s.byHost ? el('div', {className: 'pair'}, field('Incoming addresses', 'One per line.', hosts, incomingTip()), field('Port', '', port))
      : el('p', {className: 'sub', textContent: 'Incoming: port ' + entrance(s.frontend).ports.join(', ')}),
    field('Outgoing address', s.targets > 1 ? 'This service has several targets. Change them in the raw file.' : s.targets ? '' : 'HAProxy answers this itself.', target),
    isNew ? field('Name', 'Optional. Shown in the traffic dashboard.', name) : '',
    enabledRow, lanRow,
    s.web ? field('Blocked URLs', 'One path per line, such as /admin. Use /admin/* for everything below it.', blocked) : '',
    s.moreBlocks ? el('p', {className: 'sub hint', textContent: 'The raw file blocks more URLs, but only for some of these addresses.'}) : '',
    healthRow, healthField,
    s.shared ? el('p', {className: 'notice', textContent: 'Other entries lead to the same target. All settings except the incoming addresses apply to them too.'}) : '',
  ], isNew ? 'Add' : 'Save', () => edit({action: isNew ? 'add' : 'update', frontend: s.frontend ?? '', service: {
    backend: isNew ? name.value.trim() : s.backend, byHost: s.byHost, frontend: s.byHost ? port.value : s.frontend,
    hosts: lines(hosts), target: target.value, enabled: enabled.checked, lanOnly: lanOnly.checked,
    blocked: lines(blocked), health: health_.checked, healthPath: healthPath.value,
  }}));
}

// diff compares line by line (longest common subsequence of the changed part).
function diff(before, after) {
  const a = before.split('\n'), b = after.split('\n');
  let head = 0, tail = 0;
  while (head < a.length && head < b.length && a[head] === b[head]) head++;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++;
  const x = a.slice(head, a.length - tail), y = b.slice(head, b.length - tail), out = a.slice(0, head).map(t => [' ', t]);
  if (x.length * y.length > 4e6) out.push(...x.map(t => ['-', t]), ...y.map(t => ['+', t]));
  else {
    const n = y.length + 1, lcs = new Uint32Array((x.length + 1) * n);
    for (let i = x.length - 1; i >= 0; i--) for (let j = y.length - 1; j >= 0; j--)
      lcs[i * n + j] = x[i] === y[j] ? lcs[(i + 1) * n + j + 1] + 1 : Math.max(lcs[(i + 1) * n + j], lcs[i * n + j + 1]);
    for (let i = 0, j = 0; i < x.length || j < y.length;) {
      if (i < x.length && j < y.length && x[i] === y[j]) { out.push([' ', x[i++]]); j++; }
      else if (i < x.length && (j === y.length || lcs[(i + 1) * n + j] >= lcs[i * n + j + 1])) out.push(['-', x[i++]]);
      else out.push(['+', y[j++]]);
    }
  }
  return out.concat(a.slice(a.length - tail).map(t => [' ', t]));
}

function renderDiff(lines) {
  const near = lines.map((_, i) => lines.slice(Math.max(0, i - 3), i + 4).some(l => l[0] !== ' '));
  const box = el('div', {className: 'diff', tabIndex: 0});
  lines.forEach(([sign, text], i) => {
    if (near[i]) box.append(el('div', {className: sign === '+' ? 'add' : sign === '-' ? 'del' : '', textContent: sign + ' ' + text}));
    else if (i === 0 || near[i - 1]) box.append(el('div', {className: 'skip', textContent: '⋯'}));
  });
  return box;
}

// apply makes the draft live. The server checks it first and rolls back if
// HAProxy does not come back.
async function apply() {
  const rev = await api('/api/config/apply', {content: draft, version});
  live = rev.content;
  version = rev.version;
  render();
  setTimeout(refreshHealth, 11000); // after the next sample
}

const applyNow = () => attempt(async () => {
  const b = $('apply');
  b.disabled = true;
  b.textContent = 'Applying…';
  try {
    await syncText();
    await apply();
    notify('Your changes are live.');
  } finally {
    b.disabled = false;
    b.textContent = 'Apply';
  }
});

const review = () => attempt(async () => {
  await syncText();
  if (draft === live) return;
  dialog('Changes to haproxy.cfg', [renderDiff(diff(live, draft))], 'Apply', async () => {
    await apply();
    setTimeout(() => notify('Your changes are live.'));
  });
});

$('text').oninput = () => { $('bar').hidden = $('text').value === live; };
$('review').onclick = review;
$('apply').onclick = applyNow;
$('discard').onclick = () => attempt(async () => {
  if (confirm('Discard all changes that are not live yet?')) await load();
});
$('logout').onclick = () => attempt(async () => {
  await syncText();
  if (draft !== live && !confirm('Sign out and discard your changes?')) return;
  live = draft;
  await api('/auth/logout', {});
  location.href = '/';
});
document.querySelectorAll('[data-tab]').forEach(b => { b.onclick = () => openTab(b.dataset.tab); });
addEventListener('beforeunload', e => { if (!$('bar').hidden) e.preventDefault(); });
attempt(load).then(refreshHealth);
setInterval(() => { if (!document.hidden) refreshHealth(); }, 10000);
