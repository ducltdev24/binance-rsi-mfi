'use strict';

const $ = (id) => document.getElementById(id);

const el = {
  scanBtn: $('scanBtn'),
  autoRefresh: $('autoRefresh'),
  autoInterval: $('autoInterval'),
  banner: $('banner'),
  stats: $('stats'),
  loading: $('loading'),
  elapsed: $('elapsed'),
  progressText: $('progressText'),
  progressFill: $('progressFill'),
  empty: $('empty'),
  table: $('table'),
  thead: $('thead'),
  tbody: $('tbody'),
};

let state = { data: null, sort: { key: 'confirmations', dir: 'desc' }, busy: false };
let autoTimer = null;
let tickTimer = null;
let progressTimer = null;

/* ---------- query building ---------- */

function intervals() {
  return [...document.querySelectorAll('#intervals input:checked')].map((i) => i.value);
}

function params() {
  const q = new URLSearchParams();
  q.set('intervals', intervals().join(','));
  q.set('side', $('side').value);
  q.set('sort', $('sort').value);
  if ($('category').value) q.set('category', $('category').value);
  if ($('tier').value) q.set('tier', $('tier').value);
  if ($('age').value) q.set('age', $('age').value);
  q.set('min_confirm', $('minConfirm').value);
  q.set('min_volume', $('minVolume').value);
  q.set('top', $('top').value);
  q.set('rsi_period', $('rsiPeriod').value);
  q.set('mfi_period', $('mfiPeriod').value);
  q.set('rsi_low', $('rsiLow').value);
  q.set('rsi_high', $('rsiHigh').value);
  q.set('mfi_low', $('mfiLow').value);
  q.set('mfi_high', $('mfiHigh').value);
  q.set('smoothing', $('smoothing').value);
  q.set('closed_only', $('closedOnly').value);
  const symbols = $('symbols').value.trim();
  if (symbols) q.set('symbols', symbols.toUpperCase());
  return q;
}

/* ---------- scanning ---------- */

async function scan() {
  if (state.busy) return;
  if (intervals().length === 0) return showError('Chọn ít nhất một khung thời gian.');

  state.busy = true;
  el.scanBtn.disabled = true;
  el.scanBtn.textContent = 'Đang quét…';
  el.banner.hidden = true;
  el.table.hidden = true;
  el.empty.hidden = true;
  el.loading.hidden = false;
  startTicker();

  try {
    const res = await fetch('/api/scan?' + params().toString());
    const body = await res.json();
    if (!res.ok) throw new Error(body.error || `HTTP ${res.status}`);
    state.data = body;
    render();
  } catch (err) {
    showError(err.message || String(err));
  } finally {
    stopTicker();
    state.busy = false;
    el.loading.hidden = true;
    el.scanBtn.disabled = false;
    el.scanBtn.textContent = 'Quét ngay';
  }
}

function showError(msg) {
  el.banner.className = 'banner';
  el.banner.textContent = 'Lỗi: ' + msg;
  el.banner.hidden = false;
}

function startTicker() {
  const t0 = Date.now();
  el.elapsed.textContent = '0.0s';
  el.progressText.textContent = 'Đang lấy danh sách cặp từ Binance…';
  el.progressFill.style.width = '0%';

  tickTimer = setInterval(() => {
    el.elapsed.textContent = ((Date.now() - t0) / 1000).toFixed(1) + 's';
  }, 100);

  // The server reports how many pairs it has finished; a full-market scan can
  // run well over a minute, so show real progress rather than a bare spinner.
  progressTimer = setInterval(pollProgress, 700);
  pollProgress();
}

async function pollProgress() {
  try {
    const res = await fetch('/api/progress', { cache: 'no-store' });
    if (!res.ok) return;
    const p = await res.json();
    if (!p.running) return;
    if (p.phase === 'scan' && p.total > 0) {
      const pct = Math.round((p.done / p.total) * 100);
      el.progressText.textContent = `Đang quét ${p.done}/${p.total} cặp… (${pct}%)`;
      el.progressFill.style.width = pct + '%';
    } else {
      el.progressText.textContent = 'Đang lấy danh sách cặp từ Binance…';
    }
  } catch (_) {
    /* the scan request itself surfaces any real failure */
  }
}

function stopTicker() {
  clearInterval(tickTimer);
  clearInterval(progressTimer);
  tickTimer = null;
  progressTimer = null;
}

/* ---------- rendering ---------- */

function render() {
  const d = state.data;
  if (!d) return;

  const results = d.results || [];
  const longs = results.filter((r) => r.bias === 'LONG').length;
  const shorts = results.filter((r) => r.bias === 'SHORT').length;

  $('statScanned').textContent = d.pairs_scanned;
  $('statMatched').textContent = results.length;
  $('statLong').textContent = longs;
  $('statShort').textContent = shorts;
  $('statElapsed').textContent = (d.elapsed_ms / 1000).toFixed(1) + 's';
  $('statTime').textContent = new Date(d.generated_at).toLocaleTimeString('vi-VN');
  el.stats.hidden = false;

  if (results.length === 0) {
    el.empty.hidden = false;
    el.table.hidden = true;
    return;
  }
  el.empty.hidden = true;
  renderHead(d.intervals);
  renderBody(sorted(results), d.intervals);
  el.table.hidden = false;
}

// Vietnamese labels for the sector slugs the API returns.
const CATEGORY_LABELS = {
  platform: 'Nền tảng',
  defi: 'DeFi',
  infra: 'Hạ tầng',
  ai: 'AI',
  gaming: 'Gaming',
  meme: 'Meme',
  stock: 'Cổ phiếu',
  stablecoin: 'Stablecoin',
  other: '—',
};

const TIER_LABELS = {
  large: 'Large cap (≥ 10B)',
  mid: 'Mid cap (1B–10B)',
  small: 'Small cap (100M–1B)',
  micro: 'Micro cap (< 100M)',
  unknown: 'Không rõ',
};

const AGE_LABELS = {
  new: 'Mới niêm yết (dưới 3 tháng)',
  recent: 'Gần đây (3–12 tháng)',
  established: 'Ổn định (1–3 năm)',
  veteran: 'Lâu năm (trên 3 năm)',
  unknown: 'Chưa rõ',
};

const COLUMNS = [
  { key: '_rank', label: '#', sortable: false },
  { key: 'symbol', label: 'Cặp', sortable: true },
  { key: 'category', label: 'Nhóm', sortable: true },
  { key: 'market_cap', label: 'Vốn hoá', sortable: true, num: true },
  { key: 'listed_at', label: 'Niêm yết', sortable: true },
  { key: 'price', label: 'Giá', sortable: true, num: true },
  { key: 'change_pct_24h', label: '24h %', sortable: true, num: true },
  { key: 'quote_volume_24h', label: 'Vol 24h', sortable: true, num: true },
  { key: 'bias', label: 'Hướng', sortable: true },
  { key: 'confirmations', label: 'Xác nhận', sortable: true, num: true },
];

function renderHead(ivs) {
  el.thead.innerHTML = '';
  const cells = COLUMNS.map((c) => ({ ...c }));
  ivs.forEach((iv) => cells.push({ key: 'iv:' + iv, label: iv + ' RSI/MFI', sortable: false }));

  for (const c of cells) {
    const th = document.createElement('th');
    th.textContent = c.label;
    if (c.sortable) {
      th.classList.add('sortable');
      if (state.sort.key === c.key) {
        const arrow = document.createElement('span');
        arrow.className = 'arrow';
        arrow.textContent = state.sort.dir === 'desc' ? ' ▼' : ' ▲';
        th.appendChild(arrow);
      }
      th.onclick = () => {
        state.sort = state.sort.key === c.key
          ? { key: c.key, dir: state.sort.dir === 'desc' ? 'asc' : 'desc' }
          : { key: c.key, dir: 'desc' };
        render();
      };
    }
    el.thead.appendChild(th);
  }
}

function sorted(results) {
  const { key, dir } = state.sort;
  const mul = dir === 'desc' ? -1 : 1;
  return [...results].sort((a, b) => {
    const x = a[key], y = b[key];
    if (typeof x === 'number' && typeof y === 'number') return (x - y) * mul;
    return String(x).localeCompare(String(y)) * mul;
  });
}

function renderBody(results, ivs) {
  el.tbody.innerHTML = '';

  results.forEach((r, i) => {
    const tr = document.createElement('tr');
    tr.appendChild(td(String(i + 1), 'rank'));

    const pair = td('', 'pair');
    const link = document.createElement('a');
    link.href = `https://www.binance.com/en/trade/${r.base}_${r.quote}`;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.textContent = r.symbol;
    pair.appendChild(link);
    tr.appendChild(pair);

    // Scans stored before sectors existed have no category field.
    const cat = r.category || 'other';
    const sector = document.createElement('td');
    sector.appendChild(pill(CATEGORY_LABELS[cat] || cat, 'cat cat-' + cat));
    tr.appendChild(sector);

    const mcap = td(formatMarketCap(r.market_cap), 'num mcap');
    if (r.tier && r.tier !== 'unknown') {
      mcap.title = `${TIER_LABELS[r.tier] || r.tier}${r.market_cap_rank ? ` · hạng #${r.market_cap_rank}` : ''}`;
      mcap.classList.add('tier-' + r.tier);
    } else {
      mcap.title = 'Không có dữ liệu vốn hoá (cổ phiếu token hoá hoặc coin ngoài top 2000)';
    }
    tr.appendChild(mcap);

    const listed = td(formatListed(r.listed_at), 'num listed');
    if (r.age && r.age !== 'unknown') {
      listed.title = AGE_LABELS[r.age] || r.age;
      listed.classList.add('age-' + r.age);
    } else {
      listed.title = 'Chưa lấy ngày niêm yết (cần MySQL hoặc bộ lọc tuổi)';
    }
    tr.appendChild(listed);

    tr.appendChild(td(formatPrice(r.price), 'num'));

    const chg = td((r.change_pct_24h >= 0 ? '+' : '') + r.change_pct_24h.toFixed(2) + '%', 'num');
    chg.classList.add(r.change_pct_24h >= 0 ? 'up' : 'down');
    tr.appendChild(chg);

    tr.appendChild(td(formatVolume(r.quote_volume_24h), 'num'));

    const bias = document.createElement('td');
    bias.appendChild(pill(r.bias === 'LONG' ? 'LONG' : r.bias === 'SHORT' ? 'SHORT' : '–',
      r.bias === 'LONG' ? 'long' : r.bias === 'SHORT' ? 'short' : ''));
    tr.appendChild(bias);

    tr.appendChild(td(`${r.confirmations}/${ivs.length}`, 'num'));

    const byInterval = {};
    (r.intervals || []).forEach((iv) => { byInterval[iv.interval] = iv; });
    ivs.forEach((name) => tr.appendChild(signalCell(byInterval[name])));

    el.tbody.appendChild(tr);
  });
}

function signalCell(iv) {
  const cell = document.createElement('td');
  const box = document.createElement('span');
  box.className = 'cell';

  if (!iv || iv.error) {
    box.classList.add('na');
    if (iv && iv.insufficient) {
      box.textContent = 'n/a';
      box.title = 'Cặp mới niêm yết, chưa đủ nến cho khung này';
    } else {
      box.textContent = iv && iv.error ? 'lỗi' : '–';
      box.title = (iv && iv.error) || 'không có dữ liệu';
    }
    cell.appendChild(box);
    return cell;
  }

  const dir = iv.signal.direction;
  if (dir === 'LONG') box.classList.add('long');
  if (dir === 'SHORT') box.classList.add('short');
  if (iv.signal.strength >= 2) box.classList.add('strong');

  box.append(iv.rsi.toFixed(1));
  const sep = document.createElement('span');
  sep.className = 'sep';
  sep.textContent = '/';
  box.appendChild(sep);
  box.append(iv.mfi.toFixed(1));

  if (dir !== 'NEUTRAL') {
    const tag = document.createElement('b');
    tag.textContent = (dir === 'LONG' ? 'L' : 'S') + (iv.signal.strength >= 2 ? '!' : '');
    box.appendChild(tag);
  }
  box.title = `${iv.interval} — RSI ${iv.rsi.toFixed(2)} · MFI ${iv.mfi.toFixed(2)} — ${iv.signal.label}`;
  cell.appendChild(box);
  return cell;
}

function td(text, cls) {
  const cell = document.createElement('td');
  if (cls) cell.className = cls;
  cell.textContent = text;
  return cell;
}

function pill(text, cls) {
  const span = document.createElement('span');
  span.className = 'pill' + (cls ? ' ' + cls : '');
  span.textContent = text;
  return span;
}

function formatPrice(p) {
  if (p >= 1000) return p.toFixed(2);
  if (p >= 1) return p.toFixed(4);
  if (p >= 0.01) return p.toFixed(5);
  return p.toFixed(8);
}

function formatListed(iso) {
  if (!iso) return '–';
  const d = new Date(iso);
  if (isNaN(d)) return '–';
  return d.toISOString().slice(0, 10);
}

function formatMarketCap(v) {
  if (!v || v <= 0) return '–';
  if (v >= 1e12) return (v / 1e12).toFixed(2) + 'T';
  return formatVolume(v);
}

function formatVolume(v) {
  if (v >= 1e9) return (v / 1e9).toFixed(2) + 'B';
  if (v >= 1e6) return (v / 1e6).toFixed(1) + 'M';
  if (v >= 1e3) return (v / 1e3).toFixed(1) + 'K';
  return String(Math.round(v));
}

/* ---------- wiring ---------- */

function syncAutoRefresh() {
  clearInterval(autoTimer);
  autoTimer = null;
  if (el.autoRefresh.checked) {
    autoTimer = setInterval(scan, Number(el.autoInterval.value) * 1000);
  }
}

el.scanBtn.addEventListener('click', scan);
el.autoRefresh.addEventListener('change', syncAutoRefresh);
el.autoInterval.addEventListener('change', syncAutoRefresh);
$('symbols').addEventListener('keydown', (e) => { if (e.key === 'Enter') scan(); });

// Paint the last stored scan first — it arrives in milliseconds from MySQL,
// whereas a fresh full-market scan takes over a minute. Only scan on load when
// there is no history to show.
async function boot() {
  try {
    const res = await fetch('/api/last');
    if (!res.ok) throw new Error('no history');
    const body = await res.json();
    state.data = body;
    render();
    showStale(Number(res.headers.get('X-Scan-Age') || 0));
  } catch (_) {
    scan();
  }
}

function showStale(ageSeconds) {
  const when = new Date(state.data.generated_at).toLocaleString('vi-VN');
  const age = ageSeconds >= 3600
    ? `${Math.round(ageSeconds / 3600)} giờ`
    : `${Math.max(1, Math.round(ageSeconds / 60))} phút`;
  el.banner.className = 'banner info';
  el.banner.textContent = `Đang xem kết quả đã lưu lúc ${when} (${age} trước). Bấm “Quét ngay” để cập nhật.`;
  el.banner.hidden = false;
}

boot();
