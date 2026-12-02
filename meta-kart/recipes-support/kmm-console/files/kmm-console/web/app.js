'use strict';
// LTE の設定の画面。状態は /api/lte/status (lte status)、書き込みは /api/lte/apply (lte set) に頼む。
// 操作の POST には X-KMM-Console の見出しを付ける (ほかのサイトからの送信を弾くため)。

const $ = (id) => document.getElementById(id);

// 入力欄を埋めるだけのボタンの値。SORACOM の値は、SIM が届いて確かめるまでは仮
const PRESETS = {
  soracom: { apn: 'soracom.io', ip: 'IPv4', auth: 'CHAP', user: 'sora', pass: 'sora' },
  povo: { apn: 'povo.jp', ip: 'IPv4v6', auth: 'None', user: '', pass: '' },
};
const REG = { 0: 'Not registered', 1: 'Registered (home)', 2: 'Searching', 3: 'Denied', 4: 'Unknown', 5: 'Registered (roaming)' };
const CAUSE = { EMM_CAUSE_ESM_FAILURE: 'The network rejected the APN (ESM failure)' };
const reAPN = /^[A-Za-z0-9][A-Za-z0-9.-]{0,99}$/;
const reCred = /^[\x20\x21\x23-\x5b\x5d-\x7e]{0,64}$/;

let st = null;          // 最後に取れた状態
let filled = false;     // 入力欄を今の設定で埋めたか
let applying = false;
let watchUntil = 0;     // Apply のあと、状態の移り変わりを記録する期限
let lastKey = '';

const esc = (s) => String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
const hhmmss = () => new Date().toTimeString().slice(0, 8);
const registered = (s) => s.reg === 1 || s.reg === 5;

function raw(s, cmd) {
  const r = (s.raw || []).find((x) => x.cmd === cmd);
  if (!r) return '';
  return (r.resp || []).join(' ') || r.err || '';
}

// 一行の状態: [種類, 文]
function summary(s) {
  if (!s.present) {
    return s.restarting ? ['trying', 'Restarting the modem…'] : ['odd', 'The LTE dongle is not connected (no AT port)'];
  }
  if (!s.answering) {
    return s.restarting ? ['trying', 'Restarting the modem… (the AT port is back, waiting for an answer)']
      : ['odd', `The modem does not answer: ${s.error || '?'}`];
  }
  if (s.sim && s.sim !== 'READY') return ['odd', `No usable SIM card (${s.sim})`];
  if (registered(s)) {
    const where = s.reg === 5 ? 'roaming' : 'home';
    return (s.addrs || []).length
      ? ['normal', `Connected: registered on LTE (${where}) and the data connection has an address`]
      : ['trying', `Registered on LTE (${where}), but the data connection has no address yet`];
  }
  if (s.reg === 3) return ['odd', 'Denied by the network: usually the APN or the authentication is wrong for this SIM (or the SIM is not active)'];
  if (s.reg === 2) return ['trying', 'Searching for the network'];
  if (s.reg === 0) return ['trying', 'Not registered and not searching'];
  return ['odd', 'The registration state is unknown'];
}

function row(th, td, cls, code) {
  return `<tr><th>${esc(th)}</th><td${cls ? ` class="${cls}"` : ''}>${td}</td><td><code>${esc(code || '')}</code></td></tr>`;
}

function render(s) {
  $('host').textContent = s.host || 'device';
  document.title = 'KMM Console';
  const [kind, text] = summary(s);
  $('state').className = `state ${kind}`;
  $('state').textContent = text;

  let h = '';
  if (s.present && s.answering) {
    const reg = s.reg in REG ? REG[s.reg] : '—';
    const regCls = registered(s) ? 'ok' : s.reg === 3 ? 'bad' : s.reg === 2 ? 'warn' : '';
    h += row('Registration', esc(reg), regCls, raw(s, 'AT+CEREG?'));
    h += row('Network', s.oper ? esc(`${s.oper} · ${s.act}`) : '—', '', raw(s, 'AT+COPS?'));
    h += row('Signal', s.rssi >= 0 && s.rssi <= 31 ? `${s.dbm} dBm (CSQ ${s.rssi})` : 'unknown', '', raw(s, 'AT+CSQ'));
    h += row('Data address', (s.addrs || []).length ? s.addrs.map(esc).join('<br>') : '—', '', raw(s, 'AT+CGPADDR=1').slice(0, 40));
    // +CEER は最後の理由が残り続けるので、拒否されているときだけ出す
    const cause = s.reg === 3 && s.cause ? (CAUSE[s.cause] || s.cause) : '—';
    h += row('Reject cause', esc(cause), s.reg === 3 ? 'bad' : '', s.reg === 3 ? raw(s, 'AT+CEER') : '');
    h += row('SIM', esc(s.sim === 'READY' ? `ready · ICCID ${s.iccid || '?'}` : s.sim || '?'), s.sim === 'READY' ? '' : 'bad', raw(s, 'AT+CPIN?'));
  }
  const dongle = s.present
    ? `${esc(s.dongle)}${s.model ? ` (${esc(s.model)})` : ''} · ${esc(s.usb || '')} · AT <code>${esc(s.port)}</code>`
      + (s.iface ? ` · <code>${esc(s.iface)}</code> ${esc((s.iface_addrs || []).filter((a) => a.includes('.')).join(' ') || 'no address')}` : '')
    : '—';
  h += `<tr><th>Dongle</th><td colspan="2">${dongle}</td></tr>`;
  $('rows').innerHTML = h;

  const c = s.settings;
  const v = (x) => (x ? esc(x) : '—');
  $('cur').innerHTML = c
    ? `<tr><th>APN</th><td>${v(c.apn)}</td></tr><tr><th>IP type</th><td>${v(c.ip)}</td></tr>`
      + `<tr><th>Authentication</th><td>${v(c.auth)}</td></tr><tr><th>User</th><td>${v(c.user)}</td></tr>`
      + `<tr><th>Password</th><td>${v(c.pass)}</td></tr>`
    : `<tr><td>${s.present && s.answering ? 'No settings for CID 1' : '—'}</td></tr>`;

  $('raw').innerHTML = (s.raw || []).map((r) => `${esc(r.cmd.padEnd(14))} ${r.err ? `<span class="err">${esc((r.resp || []).join(' ') || r.err)}</span>` : esc((r.resp || []).join('\n' + ' '.repeat(15)))}`).join('\n');

  if (c && !filled) {
    fill(c);
    filled = true;
  }
  updateButtons();
  watch(s, kind, text);
}

// Apply のあと、状態が変わるたびに記録に足す
function watch(s, kind, text) {
  if (Date.now() > watchUntil) return;
  const key = `${s.present}/${s.answering}/${s.reg}/${(s.addrs || []).length > 0}`;
  if (key === lastKey) return;
  lastKey = key;
  let line;
  if (!s.present) line = 'The modem dropped off USB (restarting)';
  else if (!s.answering) line = 'The AT port is back, waiting for the modem';
  else if (registered(s) && (s.addrs || []).length) line = `Connected: ${REG[s.reg]}, address ${s.addrs[0]}`;
  else if (s.reg === 3) line = `Registration: Denied (${s.cause || '?'})`;
  else line = `Registration: ${REG[s.reg] || '?'}`;
  logLine(line);
  if (kind === 'normal' || s.reg === 3) watchUntil = Date.now() + 5000; // 決着したら、少しだけ見てやめる
}

function logLine(t) {
  const l = $('log');
  l.hidden = false;
  l.textContent += `${hhmmss()}  ${t}\n`;
  l.scrollTop = l.scrollHeight;
}

function fill(p) {
  $('apn').value = p.apn || '';
  $('ip').value = ['IPv4v6', 'IPv4', 'IPv6'].includes(p.ip) ? p.ip : 'IPv4v6';
  $('auth').value = ['None', 'PAP', 'CHAP'].includes(p.auth) ? p.auth : 'None';
  $('user').value = p.user || '';
  $('pass').value = p.pass || '';
  updateButtons();
}

function form() {
  const none = $('auth').value === 'None';
  return { apn: $('apn').value.trim(), ip: $('ip').value, auth: $('auth').value, user: none ? '' : $('user').value, pass: none ? '' : $('pass').value };
}

function problem(f) {
  if (!reAPN.test(f.apn)) return "APN: use letters, digits, '.' and '-' only";
  if (!reCred.test(f.user) || !reCred.test(f.pass)) return 'User and password: printable ASCII only, without " and \\';
  return '';
}

// 入力欄がドングルに今入っている値と同じか (認証が None ならユーザー名とパスワードは比べない)
function unchanged(f, c) {
  if (!c) return false;
  const norm = (x) => [x.apn, x.ip, x.auth, x.auth === 'None' ? '' : x.user, x.auth === 'None' ? '' : x.pass].join('\n');
  return norm(f) === norm(c);
}

function updateButtons() {
  const none = $('auth').value === 'None';
  $('user').disabled = none;
  $('pass').disabled = none;
  const f = form();
  const p = problem(f);
  $('form-warn').hidden = !p;
  $('form-warn').textContent = p;
  const same = !!st && unchanged(f, st.settings);
  $('apply').disabled = applying || !!p || same || !(st && st.present && st.answering);
  $('apply').title = same ? 'Nothing to change: the fields are the same as the current settings' : '';
}

// 返事が来ないまま黙らないよう、待つ時間に上限を付ける
async function fetchT(url, opts, ms) {
  const ac = new AbortController();
  const t = setTimeout(() => ac.abort(), ms);
  try {
    return await fetch(url, { ...opts, signal: ac.signal });
  } catch (e) {
    throw ac.signal.aborted ? new Error(`no answer in ${ms / 1000} s`) : e;
  } finally {
    clearTimeout(t);
  }
}

async function apply() {
  const f = form();
  const desc = `APN ${f.apn}, ${f.ip}, ${f.auth}${f.auth !== 'None' ? `, user ${f.user}` : ''}`;
  if (!confirm(`Write these settings to the dongle and restart the modem?\n\n${desc}\n\nThe LTE connection drops for a few seconds.`)) return;
  applying = true;
  updateButtons();
  $('log').textContent = '';
  logLine(`Writing: ${desc}…`);
  try {
    const r = await fetchT('api/lte/apply', { method: 'POST', headers: { 'X-KMM-Console': '1', 'Content-Type': 'application/json' }, body: JSON.stringify(f) }, 30000);
    const j = await r.json();
    (j.log || []).forEach(logLine);
    if (!j.ok) {
      logLine(`Failed: ${j.message}`);
    } else {
      lastKey = '';
      watchUntil = Date.now() + 120000;
    }
  } catch (e) {
    logLine(`Failed: ${e.message}`);
    if (/no answer/.test(e.message)) logLine('The device may still apply the change later: watch Current settings');
  } finally {
    applying = false;
    updateButtons();
  }
}

async function poll() {
  try {
    const r = await fetchT('api/lte/status', { cache: 'no-store' }, 8000);
    if (!r.ok) throw new Error(`${r.status} ${r.statusText}`);
    st = await r.json();
    render(st);
    $('conn').className = 'conn ok';
    $('conn').textContent = `Connected · ${hhmmss()}`;
  } catch (e) {
    $('conn').className = 'conn bad';
    $('conn').textContent = `No answer from the device (${e.message})`;
  }
  setTimeout(poll, 2000);
}

$('p-soracom').onclick = () => fill(PRESETS.soracom);
$('p-povo').onclick = () => fill(PRESETS.povo);
['apn', 'ip', 'auth', 'user', 'pass'].forEach((id) => { $(id).oninput = updateButtons; $(id).onchange = updateButtons; });
$('apply').onclick = apply;
poll();
