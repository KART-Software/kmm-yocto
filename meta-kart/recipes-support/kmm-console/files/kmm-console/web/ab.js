'use strict';
// Update のページ (Linux・M コア・SPL の A/B)。状態は /api/ab/status (中身は ab status)、操作は /api/ab/* に頼む。
// 操作の POST には X-KMM-Console の見出しを付ける (ほかのサイトからの送信を弾くため)。

const $ = (id) => document.getElementById(id);
const SLOT = (s) => (s ? s.toUpperCase() : '?');
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

let st = null;        // 最後に取れた状態
let file = null;      // 選んだ更新のファイル
let fileMan = null;   // その目録
let busy = false;     // この画面で操作中

async function getJSON(path) {
  const r = await fetch(path, { cache: 'no-store' });
  if (!r.ok) throw new Error(`${r.status} ${r.statusText}`);
  return r.json();
}

async function post(path) {
  const r = await fetch(path, { method: 'POST', headers: { 'X-KMM-Console': '1' } });
  if (!r.ok && r.status !== 409) throw new Error(`${r.status} ${r.statusText}`);
  return r.json();
}

// ---------------------------------------------------------------- 状態の読み取り

function linuxState(a, ready, lt) {
  const run = a.LINUX_RUNNING, slot = a.LINUX_SLOT, trying = a.LINUX_TRY === '1';
  if (!trying && slot === run) {
    if (ready && ready.TARGET) {
      return { kind: 'ready', text: `Slot ${SLOT(ready.TARGET)} is written but not tried yet. Linux is committed on slot ${SLOT(run)}` };
    }
    if (lt && lt.TO && lt.TO !== run) {
      return { kind: 'odd', text: `Linux is committed on slot ${SLOT(run)}. A write or trial of slot ${SLOT(lt.TO)} was left uncommitted (it may have fallen back to the committed slot)` };
    }
    return { kind: 'normal', text: `Linux is committed on slot ${SLOT(run)} (no trial)` };
  }
  if (trying && slot === run) {
    return { kind: 'trying', text: `Linux is trying slot ${SLOT(run)} (bootcount ${a.LINUX_BOOTCOUNT}). Rebooting without committing makes the SPL fall back to slot ${SLOT(a.LINUX_FALLBACK)}` };
  }
  return { kind: 'odd', text: `env ab_slot (${SLOT(slot)}) differs from the running slot (${SLOT(run)}) (upgrade_available=${a.LINUX_TRY})` };
}

// /etc/buildinfo の meta-kart の行 (例: "meta-kart = main:c5ea56b... -- modified") から版を作る
function imageVersion(buildinfo) {
  const m = /^meta-kart\s*=\s*([^:\s]+):([0-9a-f]+)(.*)$/m.exec(buildinfo || '');
  if (!m) return 'unknown (the image has no /etc/buildinfo)';
  return `meta-kart ${m[1]} ${m[2].slice(0, 7)}${/modified/.test(m[3]) ? ' + uncommitted changes' : ''}`;
}

function bootPath(p) {
  return { falcon: 'falcon path', proper: 'proper path', unknown: 'unknown (old SPL without A/B)' }[p] || (p || '?');
}

// Linux・M コア・SPL の面の表 (互いに独立した 3 つの A/B。U-Boot と ATF は Linux の BOOT の中)
function targetRows(a, lt) {
  const run = a.LINUX_RUNNING, slot = a.LINUX_SLOT, trying = a.LINUX_TRY === '1';
  const face = (x) => (x ? `slot ${SLOT(x)}` : '—');
  let lnote = trying ? `trying (bootcount ${a.LINUX_BOOTCOUNT}, falls back to slot ${SLOT(a.LINUX_FALLBACK)})` : 'committed';
  if (!trying && lt && lt.TO && lt.TO !== run) lnote += ` / a record of a trial of slot ${SLOT(lt.TO)} remains`;
  let mnote = `${a.MCORE_STATE || '?'}, keepalive ${a.MCORE_KEEPALIVE || '?'}`;
  if (a.MCORE_TRY_PENDING) mnote += ` / tries slot ${SLOT(a.MCORE_TRY_PENDING)} on the next boot`;
  if (a.MCORE_LAST_TRY) mnote += ` / last trial: ${a.MCORE_LAST_TRY}`;
  const snote = (a.SPL_COPIES === 'IDENTICAL' ? 'A and B are identical' : `A and B differ (${a.SPL_COPIES || '?'})`)
    + `, A/B-aware A=${a.SPL_A_AB || '?'} B=${a.SPL_B_AB || '?'}`;
  return [
    [['Linux', 'BOOT p1/p2, root p5/p6'], face(run), face(slot), lnote],
    [['M core', 'mcore-a/b.img on p3'], face(a.MCORE_RUNNING), face(a.MCORE_SLOT), mnote],
    [['SPL', 'A/B copies outside the partitions'], a.SPL_RUNNING_COPY ? `copy ${a.SPL_RUNNING_COPY}` : '—', '— (chosen by the ROM)', snote],
  ];
}

// /etc/buildinfo の "名前 = 値" の行 (DISTRO と各レイヤーのブランチ:コミット)
function buildinfoRows(text) {
  const rows = [];
  for (const line of (text || '').split('\n')) {
    const m = /^(\S+)\s*=\s*(.*)$/.exec(line.trim());
    if (m) rows.push([m[1], m[2].replace(/:([0-9a-f]{12})[0-9a-f]+/, ':$1')]);
  }
  return rows.length ? rows : [['(none)', 'this image has no /etc/buildinfo']];
}

function setBar(x) {
  $('bar-fill').style.width = `${Math.round(Math.max(0, Math.min(1, x)) * 100)}%`;
}

function fillTable(table, head, rows, slotCols = []) {
  table.replaceChildren();
  const thead = document.createElement('thead');
  if (head.length) {
    const hr = document.createElement('tr');
    for (const h of head) { const th = document.createElement('th'); th.textContent = h; hr.append(th); }
    thead.append(hr);
  }
  const tbody = document.createElement('tbody');
  for (const r of rows) {
    const tr = document.createElement('tr');
    r.forEach((v, i) => {
      const c = document.createElement(i === 0 ? 'th' : 'td');
      if (Array.isArray(v)) {
        // [名前, 置き場所] は 2 段にする
        const sub = document.createElement('small');
        sub.textContent = v[1];
        c.append(v[0], document.createElement('br'), sub);
      } else {
        c.textContent = v;
      }
      if (slotCols.includes(i)) c.className = 'slot';
      tr.append(c);
    });
    tbody.append(tr);
  }
  table.append(thead, tbody);
}

function fill(dl, rows) {
  dl.replaceChildren();
  for (const [k, v] of rows) {
    const dt = document.createElement('dt'); dt.textContent = k;
    const dd = document.createElement('dd'); dd.textContent = v ?? '';
    dl.append(dt, dd);
  }
}

function button(label, cls, fn, disabled) {
  const b = document.createElement('button');
  b.textContent = label;
  if (cls) b.className = cls;
  b.disabled = !!disabled;
  b.onclick = fn;
  return b;
}

// ---------------------------------------------------------------- 描画

function render() {
  if (!st) return;
  const a = st.ab || {};
  $('host').textContent = st.host;
  document.title = 'KMM Console';
  const ls = linuxState(a, st.ready, st.linux_try);
  const stEl = $('state-text');
  stEl.textContent = ls.text;
  stEl.className = 'state ' + ls.kind;
  const other = a.LINUX_RUNNING === 'a' ? 'b' : 'a';

  fillTable($('targets'), ['', 'Running', 'Committed (env)', 'State'], targetRows(a, st.linux_try), [1, 2]);
  fill($('facts'), [
    ['Boot path', bootPath(a.LINUX_BOOT_PATH)],
    ['Image version', imageVersion(st.buildinfo)],
    ['Kernel', a.LINUX_KERNEL],
  ]);

  const opBusy = busy || st.busy && st.job && !st.job.done;
  const acts = $('actions');
  acts.replaceChildren();
  if (ls.kind === 'ready') {
    acts.append(button(`Reboot and try slot ${SLOT(st.ready.TARGET)} (ab linux try arm)`, 'primary', () =>
      rebootOp('api/ab/linux/arm', `Reboot and try slot ${SLOT(st.ready.TARGET)}? Unless it is committed, the next reboot returns to slot ${SLOT(a.LINUX_RUNNING)}.`), opBusy));
  }
  if (ls.kind === 'trying') {
    acts.append(button(`Commit slot ${SLOT(a.LINUX_RUNNING)} (ab linux commit)`, 'primary', commit, opBusy));
    acts.append(button(`Stop the trial and return to slot ${SLOT(a.LINUX_FALLBACK)} (ab linux rollback)`, 'danger', () =>
      rebootOp('api/ab/linux/rollback', `Stop the trial and reboot into slot ${SLOT(a.LINUX_FALLBACK)}?`), opBusy));
  }
  if (ls.kind === 'normal') {
    acts.append(button(`Try slot ${SLOT(other)} (ab linux rollback)`, '', () =>
      rebootOp('api/ab/linux/rollback', `Reboot and try the version in slot ${SLOT(other)}? Unless it is committed, the next reboot returns to slot ${SLOT(a.LINUX_RUNNING)}.`), opBusy));
  }

  // M コア: 試行の予約があれば再起動、無ければもう一方の面を試す
  const mslot = a.MCORE_SLOT, mpend = a.MCORE_TRY_PENDING;
  const mother = mslot === 'a' ? 'b' : mslot === 'b' ? 'a' : '';
  if (mpend) {
    acts.append(button(`Reboot to try M core slot ${SLOT(mpend)}`, 'primary', () =>
      rebootOp('api/ab/reboot', `Reboot now? M core slot ${SLOT(mpend)} is tried once. It is committed automatically if the keepalive keeps arriving; otherwise slot ${SLOT(mslot || '?')} is used again.`), opBusy));
  } else if (mother && /^version /.test(a['MCORE_' + mother.toUpperCase()] || '')) {
    acts.append(button(`Try M core slot ${SLOT(mother)} (ab mcore rollback)`, '', () =>
      rebootOp('api/ab/mcore/rollback', `Reboot and try M core slot ${SLOT(mother)} once? It is committed automatically if the keepalive keeps arriving; otherwise slot ${SLOT(mslot)} is used again.`), opBusy));
  }
  // SPL: この起動の後に書き換えたなら再起動、A と B が違えば B を A に戻せる
  if (st.spl_mark && st.spl_mark.LAST) {
    acts.append(button('Reboot to use the rewritten SPL', 'primary', () =>
      rebootOp('api/ab/reboot', 'Reboot now? The next boot runs the SPL now in copy A.'), opBusy));
  }
  if (a.SPL_COPIES === 'DIFFER') {
    acts.append(button('Roll back the SPL: copy B → A (ab spl rollback)', 'danger', () =>
      simpleOp('api/ab/spl/rollback', 'Write SPL copy B (the previous version) back to copy A? It is used from the next boot.', $('action-log')), opBusy));
  }

  // 新しい版を入れられるのは、ふだんどおりのときと、書き込み済みで試す前 (書き直す) だけ
  const canUpdate = ls.kind === 'normal' || ls.kind === 'ready';
  $('update').hidden = !canUpdate;
  $('update-off').hidden = canUpdate;
  $('update-off').textContent = ls.kind === 'trying'
    ? 'Linux の試行中は書き込めない (先に確定するか、試行をやめて戻す)'
    : '今の状態では書き込めない (上の状態を確かめる)';
  const fileOK = fileMan && fileMan.MACHINE === st.host;
  $('btn-write').disabled = !canUpdate || !fileOK || opBusy;
  $('btn-check').disabled = !fileMan || opBusy;
  $('btn-write').textContent = `Write to slot ${SLOT(other)} (ab linux try)`;
  const mtgt = mother || 'a';
  $('btn-mcore').textContent = `Write to M core slot ${SLOT(mtgt)} (ab mcore update)`;
  $('btn-mcore').disabled = !$('f-mcore').files[0] || opBusy || !!mpend;
  $('btn-spl').textContent = 'Write to SPL copy A (ab spl update)';
  $('btn-spl').disabled = !$('f-spl').files[0] || opBusy || a.SPL_RUNNING_COPY !== 'A';

  // ab status の出力の順に並べる (st.ab は JSON で名前の順に並び替わっている)
  const lines = (st.ab_raw || '').split('\n').map((l) => /^([A-Z0-9_]+)=(.*)$/.exec(l)).filter(Boolean);
  const kv = (pred) => lines.filter((m) => pred(m[1])).map((m) => [m[1], m[2]]);
  fillTable($('d-linux'), [], kv((k) => k.startsWith('LINUX_') || k === 'BASE_DEV'));
  fillTable($('d-mcore'), [], kv((k) => k.startsWith('MCORE_')));
  fillTable($('d-spl'), [], kv((k) => k.startsWith('SPL_')));
  fillTable($('d-build'), [], buildinfoRows(st.buildinfo));
  $('d-raw').textContent = st.ab_raw || '';
}

async function refresh() {
  try {
    st = await getJSON('api/ab/status');
    $('conn').textContent = 'Connected';
    $('conn').className = 'conn ok';
    render();
  } catch (e) {
    $('conn').textContent = 'Not connected';
    $('conn').className = 'conn bad';
  }
}

function overlay(text) {
  $('overlay').hidden = !text;
  $('overlay-text').textContent = text || '';
}

function showLog(el, j) {
  el.hidden = false;
  el.textContent = (j.log || []).join('\n') || j.message || '';
}

// ---------------------------------------------------------------- 更新のファイル

// tar の先頭の目録 (manifest.txt) だけを読む。中身は "名前=値" の行
async function readManifest(f) {
  const head = new Uint8Array(await f.slice(0, 512).arrayBuffer());
  const dec = new TextDecoder();
  const name = dec.decode(head.slice(0, 100)).replace(/\0[\s\S]*$/, '');
  if (name !== 'manifest.txt') throw new Error('the first member is not manifest.txt');
  const size = parseInt(dec.decode(head.slice(124, 136)).replace(/[\0 ]/g, ''), 8);
  if (!(size > 0 && size < 65536)) throw new Error('invalid manifest size');
  const text = await f.slice(512, 512 + size).text();
  const kv = {};
  for (const line of text.split('\n')) {
    const i = line.indexOf('=');
    if (i > 0) kv[line.slice(0, i)] = line.slice(i + 1);
  }
  if (kv.FORMAT !== '1') throw new Error(`unknown format (FORMAT=${kv.FORMAT})`);
  return kv;
}

$('file').onchange = async () => {
  file = $('file').files[0] || null;
  fileMan = null;
  $('file-warn').hidden = true;
  fill($('file-info'), []);
  if (file) {
    try {
      fileMan = await readManifest(file);
      fill($('file-info'), [
        ['Machine', fileMan.MACHINE],
        ['Version', fileMan.VERSION],
        ['Built', fileMan.CREATED],
        ['File size', `${(file.size / 1e6).toFixed(0)} MB`],
      ]);
      if (st && fileMan.MACHINE !== st.host) {
        $('file-warn').textContent = `This file is for ${fileMan.MACHINE}, not for this device (${st.host})`;
        $('file-warn').hidden = false;
      }
    } catch (e) {
      $('file-warn').textContent = 'Not a valid update file: ' + e.message;
      $('file-warn').hidden = false;
    }
  }
  render();
};

function upload(mode) {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open('POST', 'api/ab/linux/update?mode=' + mode);
    x.setRequestHeader('X-KMM-Console', '1');
    x.setRequestHeader('Content-Type', 'application/octet-stream');
    x.upload.onprogress = (e) => {
      if (e.lengthComputable) setBar(e.loaded / e.total);
    };
    x.onload = () => {
      try { resolve(JSON.parse(x.responseText)); } catch (e) { reject(new Error('cannot read the response')); }
    };
    x.onerror = () => reject(new Error('the connection was cut'));
    x.send(file);
  });
}

async function runUpdate(mode) {
  const a = st.ab || {};
  const other = a.LINUX_RUNNING === 'a' ? 'b' : 'a';
  if (mode === 'write' && !confirm(`Write ${fileMan.VERSION} to BOOT and root of slot ${SLOT(other)}? What slot ${SLOT(other)} holds now is erased. The running slot ${SLOT(a.LINUX_RUNNING)} is left as it is.`)) return;
  busy = true;
  render();
  $('progress').hidden = false;
  setBar(0);
  $('phase').textContent = 'Sending the file';
  const poll = setInterval(async () => {
    try {
      const j = await getJSON('api/ab/job');
      if (j.kind && !j.done) $('phase').textContent = j.phase;
      if (j.kind) showLog($('update-log'), j);
    } catch (e) { /* 次で */ }
  }, 1000);
  let res;
  try {
    res = await upload(mode);
  } catch (e) {
    // 失敗したとき、サーバーは受け取りを打ち切って返事をすることがあり、ブラウザには
    // 「切れた」と見える。理由は /api/ab/job に残っている
    try { res = await getJSON('api/ab/job'); } catch (e2) { res = { ok: false, message: e.message, log: [] }; }
  }
  clearInterval(poll);
  $('phase').textContent = res.message || '';
  showLog($('update-log'), res);
  if (res.ok) setBar(1);
  busy = false;
  await refresh();
}

// M コアのファーム、SPL: ファイルそのものを本文で送る (小さいので一度に)
async function postFile(path, f) {
  const r = await fetch(path, {
    method: 'POST', body: f,
    headers: { 'X-KMM-Console': '1', 'Content-Type': 'application/octet-stream' },
  });
  if (!r.ok && r.status !== 409) throw new Error(`${r.status} ${r.statusText}`);
  return r.json();
}

async function fileOp(path, f, question) {
  if (!confirm(question)) return;
  busy = true;
  render();
  showLog($('file-log'), { log: [`Sending ${f.name} (${f.size} bytes)…`] });
  let res;
  try {
    res = await postFile(path, f);
  } catch (e) {
    try { res = await getJSON('api/ab/job'); } catch (e2) { res = { ok: false, message: 'Failed: ' + e.message, log: [] }; }
  }
  showLog($('file-log'), res);
  busy = false;
  await refresh();
}

async function simpleOp(path, question, logEl) {
  if (!confirm(question)) return;
  busy = true;
  render();
  let res;
  try {
    res = await post(path);
  } catch (e) {
    res = { ok: false, message: 'Failed: ' + e.message, log: [] };
  }
  showLog(logEl, res);
  busy = false;
  await refresh();
}

$('f-mcore').onchange = render;
$('f-spl').onchange = render;
$('btn-mcore').onclick = () => {
  const a = st.ab || {};
  const tgt = a.MCORE_SLOT === 'a' ? 'b' : a.MCORE_SLOT === 'b' ? 'a' : 'a';
  const f = $('f-mcore').files[0];
  fileOp('api/ab/mcore/update', f, `Write ${f.name} to M core slot ${SLOT(tgt)}? The next boot tries it once (nothing changes until then).`);
};
$('btn-spl').onclick = () => {
  const f = $('f-spl').files[0];
  fileOp('api/ab/spl/update', f, `Write ${f.name} to SPL copy A? The current copy A is kept in copy B. The SPL is the first stage of the boot: if the new one does not work, the device can only be recovered with UUU or an SD card.`);
};

$('btn-write').onclick = () => runUpdate('write');
$('btn-check').onclick = () => runUpdate('check');

// ---------------------------------------------------------------- 試す・確定・戻す

async function waitReboot(oldBoot) {
  const t0 = Date.now();
  for (;;) {
    const sec = Math.round((Date.now() - t0) / 1000);
    overlay(`Rebooting… (${sec} s)`);
    if (sec > 300) {
      overlay('The device has not come back for 5 minutes. Check its power and network, then reopen this page');
      return;
    }
    await sleep(2000);
    try {
      const s = await getJSON('api/ab/status');
      if (s.boot_id && s.boot_id !== oldBoot) break;
    } catch (e) { /* まだ戻っていない */ }
  }
  overlay(null);
}

async function rebootOp(path, question) {
  if (!confirm(question)) return;
  busy = true;
  render();
  let res;
  try {
    res = await post(path);
  } catch (e) {
    res = { ok: false, message: 'Failed: ' + e.message, log: [] };
  }
  showLog($('action-log'), res);
  if (res.ok && res.rebooting) await waitReboot(st.boot_id);
  busy = false;
  await refresh();
}

async function commit() {
  const a = st.ab || {};
  if (!confirm(`Commit slot ${SLOT(a.LINUX_RUNNING)} (ab linux commit, with health checks)? After committing, a reboot no longer returns to slot ${SLOT(a.LINUX_FALLBACK)}.`)) return;
  busy = true;
  render();
  showLog($('action-log'), { log: ['ab linux commit: checking, then committing (waits up to 3 minutes for the boot to finish)…'] });
  let res;
  try {
    res = await post('api/ab/linux/commit');
  } catch (e) {
    res = { ok: false, message: 'Failed: ' + e.message, log: [] };
  }
  showLog($('action-log'), res);
  busy = false;
  await refresh();
}

// ---------------------------------------------------------------- 始まり

refresh();
setInterval(() => { if (!busy) refresh(); }, 5000);
