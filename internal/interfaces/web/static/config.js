'use strict';
// The draft lives in this page. The server turns form edits into new text, so
// the forms and the raw editor always work on the same draft.
const $ = id => document.getElementById(id);
let live = '', version = '', draft = '', overview = {frontends: [], backends: []}, tab = 'routing';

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

function renderRouting() {
  $('routing').replaceChildren(...overview.frontends.map(f => {
    const rows = f.rules.map(r => r.editable
      ? [r.hosts.join(', '), r.backend, el('span', {className: 'row', style: 'justify-content:flex-end'},
          button('Edit', () => ruleDialog(f, r)),
          button('Delete', () => attempt(() => edit({action: 'deleteRule', frontend: f.name, line: r.line})), 'danger'))]
      : [el('code', {textContent: r.text}), r.backend, el('span', {className: 'sub', textContent: 'Raw file only'})]);
    return el('div', {className: 'panel'},
      el('div', {className: 'title'},
        el('div', {}, el('h2', {textContent: f.name}), el('span', {className: 'sub', textContent: [f.mode, ...f.binds].join(' · ')})),
        el('span', {className: 'row'},
          button('Change default', () => defaultDialog(f)),
          f.canAddRule ? button('Add host', () => ruleDialog(f)) : '')),
      rows.length ? table(['Host', 'Backend', ''], rows) : empty('No routing rules.'),
      el('p', {className: 'sub', textContent: 'Everything else goes to: ' + (f.defaultBackend || 'nothing, the request is refused')}));
  }));
  if (!overview.frontends.length) $('routing').append(empty('This configuration has no frontends.'));
}

function renderBackends() {
  $('backends').replaceChildren(
    el('div', {className: 'title', style: 'margin-top:16px'}, el('span', {className: 'sub', textContent: 'Where HAProxy sends traffic.'}), button('Add backend', () => backendDialog())),
    ...overview.backends.map(b => {
      const facts = [b.kind === 'listen' ? 'listen section' : '', b.mode, b.balance && 'balance ' + b.balance,
        b.usedBy.length ? 'used by ' + b.usedBy.join(', ') : b.kind === 'backend' ? 'not used by a rule' : ''].filter(Boolean);
      return el('div', {className: 'panel'},
        el('div', {className: 'title'},
          el('div', {}, el('h2', {textContent: b.name}), el('span', {className: 'sub', textContent: facts.join(' · ')})),
          el('span', {className: 'row'}, button('Edit', () => backendDialog(b)),
            b.kind === 'backend' && !b.usedBy.length ? button('Delete', () => attempt(() => edit({action: 'deleteBackend', target: b.name})), 'danger') : '')),
        b.servers.length ? table(['Server', 'Address', 'Options'], b.servers.map(s => [s.name, el('code', {textContent: s.address}), el('code', {textContent: s.options})])) : empty('No servers.'));
    }));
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
        notify('Backup loaded. Review the changes to make it live.');
      }))];
    })) : empty('No backups yet.')));
}

function render() {
  renderRouting();
  renderBackends();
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
  tab = name;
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

function field(label, hint, input) {
  return el('label', {}, label + ' ', el('span', {className: 'sub', textContent: hint}), input);
}
function backendSelect(value, none) {
  const names = overview.backends.map(b => b.name);
  const options = names.map(n => el('option', {value: n, textContent: n}));
  if (none) options.unshift(el('option', {value: '', textContent: none}));
  const select = el('select', {}, ...options);
  select.value = value ?? options[0]?.value ?? '';
  return select;
}

function ruleDialog(f, r) {
  const hosts = el('input', {value: r ? r.hosts.join(' ') : '', placeholder: 'app.example.com', required: true});
  const target = backendSelect(r?.backend);
  dialog(r ? 'Edit host' : 'Add host to ' + f.name,
    [field('Host names', 'separated by spaces', hosts), field('Backend', '', target)], r ? 'Update draft' : 'Add to draft',
    () => edit({action: r ? 'updateRule' : 'addRule', frontend: f.name, line: r?.line ?? 0, hosts: hosts.value.split(/[\s,]+/).filter(Boolean), target: target.value}));
}

function defaultDialog(f) {
  const target = backendSelect(f.defaultBackend, 'Nothing (refuse the request)');
  dialog('Default backend of ' + f.name, [field('Backend', 'for requests no rule matches', target)], 'Update draft',
    () => edit({action: 'setDefault', frontend: f.name, target: target.value}));
}

function backendDialog(b) {
  const name = el('input', {value: b?.name ?? '', required: true, disabled: !!b});
  const mode = el('select', {}, ...[['', 'Inherit from defaults'], ['http', 'http'], ['tcp', 'tcp']].map(([value, textContent]) => el('option', {value, textContent})));
  mode.value = b?.mode ?? '';
  const balance = el('input', {value: b?.balance ?? '', placeholder: 'roundrobin'});
  const servers = el('div');
  const addServer = s => {
    const input = (key, label, required) => el('input', {value: s[key], placeholder: label, ariaLabel: label, required, name: key});
    const row = el('div', {className: 'server'}, input('name', 'Name', true), input('address', 'Address, e.g. 192.0.2.10:8080', true), input('options', 'Options, e.g. check', false),
      button('Remove', () => row.remove(), 'danger'));
    servers.append(row);
  };
  (b?.servers ?? [{name: 'origin', address: '', options: 'check'}]).forEach(addServer);
  dialog(b ? 'Edit ' + b.name : 'Add backend', [
    field('Name', b ? 'traffic history is kept under this name' : 'also the name in the traffic dashboard', name),
    field('Mode', '', mode), field('Balance', 'optional', balance),
    el('div', {style: 'font-weight:600;margin:14px 0 5px', textContent: 'Servers'}), servers,
    button('Add server', () => addServer({name: '', address: '', options: 'check'}))], b ? 'Update draft' : 'Add to draft',
    () => edit({action: b ? 'updateBackend' : 'addBackend', backend: {
      name: name.value.trim(), mode: mode.value, balance: balance.value,
      servers: [...servers.children].map(row => Object.fromEntries([...row.querySelectorAll('input')].map(i => [i.name, i.value.trim()]))),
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

const review = () => attempt(async () => {
  await syncText();
  if (draft === live) return;
  const status = el('div', {className: 'notice', textContent: 'HAProxy is checking the configuration…'});
  const content = draft;
  const ok = dialog('Review changes', [renderDiff(diff(live, content)), status], 'Apply and reload HAProxy', async () => {
    const rev = await api('/api/config/apply', {content, version});
    live = rev.content;
    version = rev.version;
    render();
    setTimeout(() => notify('The new configuration is live.'));
  });
  ok.disabled = true;
  try {
    const r = await api('/api/config/check', {content});
    show(status, null, 'HAProxy accepts this configuration.' + (r.output ? '\n' + r.output : ''));
    ok.disabled = false;
  } catch (e) { show(status, e); }
});

$('text').oninput = () => { $('bar').hidden = $('text').value === live; };
$('review').onclick = review;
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
attempt(load);
