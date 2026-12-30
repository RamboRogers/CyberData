// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import { modelManager, activeModels, routeLabel } from './models.js';
import { agentSetup } from './connect.js';
import { remoteAccess } from './access.js';
import { pdfTools } from './pdf.js';
import { operations, localTime } from './operations.js';

const $ = (id) => document.getElementById(id);

const state = {
  csrf: '',
  remote: location.protocol === 'https:',
  view: 'search',
  mode: 'hybrid',
  status: null,
  nextCursor: '',
  currentResults: [],
  activeFile: null,
  activeMCPClient: 'hermes',
  browsePath: '',
};

const models = modelManager({ api, esc, toast, refreshStatus, loadSystemView });
const agents = agentSetup({ state, api, copyText });
const access = remoteAccess({ state, api, copyText, toast, refreshStatus });
const ops = operations({ state, api, toast, esc, refreshStatus, switchView, openInspector, openAddFolderModal });
const pdf = pdfTools({ state, api, toast, esc, refreshStatus, switchView });
let statusRequest = 0,
  searchRequest,
  inspectorRequest = 0,
  folderRequest = 0,
  systemRequest = 0,
  readerRequest = 0,
  findRequest = 0;
let returnFocus, lastQuery, foldersHash;

// --- API Helpers ---
let leaving = false;
function endSession(expired) {
  if (leaving) return;
  leaving = true;
  state.csrf = '';
  document.body.replaceChildren();
  history.replaceState(null, '', expired ? '/#expired' : '/');
  location.reload();
}

async function initSession() {
  const r = await fetch('/api/session');
  if (r.status === 401) endSession(true);
  if (!r.ok) throw new Error('Cannot connect to CyberData.');
  const data = await r.json();
  state.csrf = data.csrf_token;
  state.remote = !!data.remote;
  $('admin-strip').classList.toggle('hidden', !state.remote);
  document.querySelector('[data-view="connect"]').classList.toggle('hidden', state.remote);
  if (state.remote) {
    $('admin-host').textContent = location.host;
    $('sign-out').title = 'Session ends ' + new Date(data.expires_at).toLocaleString();
  }
}

async function api(path, opts = {}, canRenew = true) {
  const headers = Object.assign({ 'Content-Type': 'application/json' }, opts.headers || {});
  if (opts.method && opts.method !== 'GET') {
    headers['X-CyberData-CSRF'] = state.csrf;
  }
  const resp = await fetch(path, Object.assign({}, opts, { headers }));
  if (resp.status === 401) {
    endSession(true);
    throw new Error('Session ended');
  }
  const data = await resp.json().catch(() => ({}));
  if (resp.status === 403 && canRenew && data.error?.includes('CSRF')) {
    await initSession();
    return api(path, opts, false);
  }
  if (!resp.ok) {
    const error = new Error(data.error || `Request failed (${resp.status})`);
    error.status = resp.status;
    error.code = data.error_code;
    error.profiles = data.profiles;
    throw error;
  }
  return data;
}

function toast(msg, kind = 'ok') {
  const modal = document.querySelector('dialog[open]');
  if (modal && kind === 'err') {
    let error = modal.querySelector('.modal-error');
    if (!error) {
      error = document.createElement('div');
      error.setAttribute('role', 'alert');
      error.className = 'banner banner-warn modal-error';
      modal.querySelector('.modal-foot').before(error);
    }
    error.textContent = msg;
    error.scrollIntoView({ block: 'nearest' });
    return;
  }
  const region = $('toast-region');
  const el = document.createElement('div');
  el.className = `toast ${kind}`;
  el.textContent = msg;
  if (kind !== 'err') region.querySelectorAll('.toast.ok').forEach((old) => old.remove());
  region.appendChild(el);
  setTimeout(() => el.remove(), 3800);
}

async function copyText(text, success) {
  try {
    await navigator.clipboard.writeText(text);
    toast(success);
  } catch {
    toast('Could not copy. Check clipboard permissions.', 'err');
  }
}

function esc(s) {
  if (s == null) return '';
  return String(s).replace(
    /[&<>"']/g,
    (c) =>
      ({
        '&': '&amp;',
        '<': '&lt;',
        '>': '&gt;',
        '"': '&quot;',
        "'": '&#39;',
      })[c]
  );
}

function fmtBytes(n) {
  if (!n || n <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

function fmtDate(isoOrMs) {
  if (!isoOrMs) return '—';
  const d = new Date(isoOrMs);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
}

function titleCase(value) {
  return String(value)
    .replaceAll('_', ' ')
    .replace(/^./, (c) => c.toUpperCase());
}

function resultContext(file) {
  const slash = file.relative_path.lastIndexOf('/');
  return file.root_label + (slash < 0 ? '' : ' / ' + file.relative_path.slice(0, slash));
}

// Highlight literal matches in untrusted source text, escaping every fragment.
function highlighted(value, query) {
  const haystack = String(value);
  const needle = query.trim();
  if (!needle || needle.length > 200) return esc(haystack);
  const escaped = needle.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  return haystack
    .split(new RegExp('(' + escaped + ')', 'ig'))
    .map((part, i) => (i % 2 ? `<mark>${esc(part)}</mark>` : esc(part)))
    .join('');
}

const folderIcon =
  '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" aria-hidden="true"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2zM3 10h18"/></svg>';

function familyIconSVG(fam) {
  switch (fam) {
    case 'text':
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round"><rect x="4" y="2" width="16" height="20" rx="2"/><path d="M8 7h8M8 12h8M8 17h5"/></svg>';
    case 'video':
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round"><rect x="2" y="5" width="20" height="14" rx="2"/><path d="M10 9v6l5-3z"/></svg>';
    case 'audio':
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round"><circle cx="6" cy="17" r="3"/><circle cx="17" cy="15" r="3"/><path d="M9 17V5l11-2v12M9 9l11-2"/></svg>';
    case 'pdf':
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/><line x1="8" y1="13" x2="16" y2="13"/><line x1="8" y1="17" x2="13" y2="17"/></svg>';
    case 'spreadsheet':
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><rect x="3" y="4" width="18" height="16" rx="2"/><line x1="3" y1="10" x2="21" y2="10"/><line x1="9" y1="4" x2="9" y2="20"/></svg>';
    case 'image':
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="8.5" cy="9.5" r="1.5"/><path d="M21 15l-5-5L5 20"/></svg>';
    case 'archive':
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><polyline points="21 8 21 21 3 21 3 8"/><rect x="1" y="3" width="22" height="5"/><line x1="10" y1="12" x2="14" y2="12"/></svg>';
    default:
      return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/></svg>';
  }
}

function reasonBadgeHTML(r) {
  switch (r) {
    case 'semantic_summary':
      return '<span class="badge badge-accent">Semantic summary</span>';
    case 'semantic_filename':
      return '<span class="badge badge-accent">Semantic name</span>';
    case 'exact_filename':
      return '<span class="badge badge-info">Exact name</span>';
    case 'keyword':
      return '<span class="badge badge-info">Keyword</span>';
    case 'recent':
      return '<span class="badge">Recent</span>';
    default:
      return `<span class="badge">${esc(r)}</span>`;
  }
}

// --- Navigation ---
function switchView(viewName) {
  if (state.remote && (!viewName || viewName === 'connect')) viewName = 'access';
  if (![...document.querySelectorAll('.nav-item')].some((b) => b.dataset.view === viewName)) viewName = 'search';
  if (!$('inspector-drawer').classList.contains('hidden')) closeInspector();
  if (viewName !== location.hash.slice(1)) {
    history[location.hash ? 'pushState' : 'replaceState'](null, '', '#' + viewName);
  }
  const changed = viewName !== state.view;
  state.view = viewName;
  if (state.status && (viewName === 'system' || viewName === 'activity')) pdf.status(state.status);
  document.querySelectorAll('.nav-item').forEach((btn) => {
    const active = btn.dataset.view === viewName;
    btn.classList.toggle('active', active);
    if (active) {
      btn.setAttribute('aria-current', 'page');
      document.title = `${btn.querySelector('span').textContent} · CyberData`;
      if (changed) btn.scrollIntoView({ inline: 'nearest', block: 'nearest' });
    } else btn.removeAttribute('aria-current');
  });
  document.querySelectorAll('.view').forEach((sec) => {
    sec.classList.toggle('active', sec.id === `view-${viewName}`);
  });
  if (changed) window.scrollTo(0, 0);
  if (viewName === 'folders') loadFolders();
  if (viewName === 'activity') ops.loadActivity();
  if (viewName === 'schedules') ops.loadSchedules();
  if (viewName === 'search' && changed && state.status) runSearch();
  if (viewName === 'connect') renderConnectView(true);
  if (viewName === 'access') access.load();
  if (viewName === 'system') loadSystemView();
}

// --- Status Polling ---
async function refreshStatus() {
  const id = ++statusRequest;
  try {
    const st = await api('/api/status', { signal: AbortSignal.timeout(10000) });
    if (leaving || id !== statusRequest) return;
    const previous = state.status;
    const reconnected = !$('offline-banner').classList.contains('hidden');
    $('offline-banner').classList.add('hidden');
    state.status = st;
    pdf.status(st);
    ops.update(st);

    const dot = $('rail-status-dot');
    dot.className = `status-dot ${st.status || 'ready'}`;

    const lbl = $('rail-status-label');
    const meta = $('rail-status-meta');
    const activeQ = (st.queue?.queued || 0) + (st.queue?.leased || 0);
    lbl.textContent = st.indexing_paused
      ? 'Indexing paused'
      : st.active_scans
        ? 'Scanning folders'
        : activeQ
          ? `${activeQ} jobs pending`
          : st.queue.dead
            ? `${st.queue.dead} failed job${st.queue.dead === 1 ? '' : 's'}`
            : st.status === 'degraded'
              ? st.active_embeddings
                ? 'Check service'
                : 'Keyword search'
              : 'Index up to date';
    const fileCount = `${st.total_files.toLocaleString()} file${st.total_files === 1 ? '' : 's'}`;
    meta.textContent = `${fileCount} · ${fmtBytes(st.db_size_bytes)}`;
    $('nav-folder-count').textContent = String(st.roots?.length || 0);
    const sel = $('filter-root');
    const roots = JSON.stringify((st.roots || []).map((r) => [r.root_id, r.label]));
    if (sel.dataset.roots !== roots) {
      const prev = sel.value;
      sel.innerHTML =
        '<option value="">All folders</option>' +
        (st.roots || []).map((r) => `<option value="${esc(r.root_id)}">${esc(r.label)}</option>`).join('');
      sel.value = prev;
      if (sel.selectedIndex === -1) sel.value = '';
      sel.dataset.roots = roots;
    }
    $('search-vector-coverage').textContent = st.serving_generation
      ? `Semantic coverage · ${st.total_filename_vectors.toLocaleString()} of ${fileCount}`
      : `${fileCount} in index`;
    if (
      state.view === 'search' &&
      !state.activeFile &&
      (reconnected ||
        (previous &&
          (previous.total_files !== st.total_files ||
            previous.config_revision !== st.config_revision ||
            previous.active_scans !== st.active_scans ||
            previous.total_summaries !== st.total_summaries) &&
          !$('search-input').value &&
          state.currentResults.length <= 20))
    )
      runSearch();

    // Disclosure model summary
    const profiles = activeModels(st);
    $('disclosure-models').innerHTML = profiles.length
      ? 'These models can receive filenames and metadata.' +
        (profiles.filter((m) => m.role === 'embeddings').length > 1 ? ' Each embedding fallback builds a separate index.' : '') +
        profiles
          .map((m) => `<span class="model-route"><strong>${esc(routeLabel(st, m))}</strong> · ${esc(m.endpoint)}</span>`)
          .join('')
      : 'No models configured. You can search filenames immediately and add a model later.';
    const content = $('folder-allow-content');
    const destinations = (status) => activeModels(status).map((p) => p.profile_rowid).join(',');
    if ($('modal-add-folder').open && content.checked && destinations(st) !== destinations(previous)) {
      content.checked = false;
      toast('The models changed. Review the list before allowing previews and summaries.', 'err');
    }
    content.disabled = !profiles.length || $('folder-names-only').checked;
    if (content.disabled) content.checked = false;

    if (state.view === 'system') {
      renderSystemTelemetry(st);
      if (reconnected || (previous && previous.config_revision !== st.config_revision)) await loadSystemView();
      else models.health(st.model_health, st.ready_embeddings, st.model_diagnostics);
    }
    if (state.view === 'folders') loadFolders(true);
    if (state.view === 'connect') renderConnectView();
    if (state.view === 'access' && (reconnected || previous?.config_revision !== st.config_revision)) access.load();
  } catch (e) {
    if (leaving || id !== statusRequest) return;
    $('offline-banner').classList.remove('hidden');
    $('rail-status-meta').textContent = 'Reconnecting…';
    $('rail-status-dot').className = 'status-dot offline';
    $('rail-status-label').textContent = 'Service offline';
    if (state.view === 'connect') renderConnectView();
  }
}

// --- Search ---
async function runSearch(append = false) {
  const q = $('search-input').value.trim();
  const rootID = $('filter-root').value;
  const fam = $('filter-family').value;
  const ext = $('filter-ext').value.trim();
  const banner = $('search-degraded-banner');
  const days = Number($('filter-date').value);
  const queryKey = JSON.stringify([q, rootID, fam, ext, days, state.mode]);
  if (queryKey !== lastQuery) append = false;
  lastQuery = queryKey;
  searchRequest?.abort();
  const controller = new AbortController();
  searchRequest = controller;
  $('results-list').setAttribute('aria-busy', 'true');
  document.querySelector('.search-submit').setAttribute('aria-busy', 'true');
  $('btn-load-more').disabled = true;
  $('search-meta-text').textContent = 'Searching…';
  $('filter-clear').classList.toggle('hidden', !(q || rootID || fam || ext || days || state.mode !== 'hybrid'));

  try {
    const res = await api('/api/search', {
      signal: controller.signal,
      method: 'POST',
      body: JSON.stringify({
        query: q,
        mode: state.mode,
        root_id: rootID,
        file_family: fam,
        extension: ext,
        modified_after: days ? new Date(Date.now() - days * 86400000).toISOString() : '',
        limit: 20,
        cursor: append ? state.nextCursor : '',
      }),
    });

    if (controller.signal.aborted) return;
    if (res.degradation_reason) {
      banner.innerHTML = `${esc(res.degradation_reason)} <button class="text-btn" data-go="system">Review models</button>`;
      banner.classList.remove('hidden');
    } else {
      banner.classList.add('hidden');
    }

    state.nextCursor = res.next_cursor || '';
    if (append) {
      state.currentResults = state.currentResults.concat(res.results || []);
    } else {
      state.currentResults = res.results || [];
    }

    const metaText = $('search-meta-text');
    if (!q) {
      metaText.textContent = `Recently modified · ${state.currentResults.length} shown`;
    } else {
      metaText.textContent = `${res.total_candidates.toLocaleString()} ${res.total_candidates === 1 ? 'match' : 'matches'} · ${titleCase(res.effective_mode)} · ${res.latency_ms} ms`;
    }

    const focus = document.activeElement;
    const returnID = focus?.dataset?.fileId;
    const firstAdded =
      append && focus === $('btn-load-more') ? state.currentResults.length - res.results.length : null;
    renderResults(state.currentResults, q);
    if (returnID)
      $('results-list')
        .querySelector(`[data-file-id="${CSS.escape(returnID)}"]`)
        ?.focus({ preventScroll: true });
    if (firstAdded != null) $('results-list').querySelectorAll('.result-row')[firstAdded]?.focus();
    $('load-more-wrap').classList.toggle('hidden', !state.nextCursor);
  } catch (err) {
    if (controller.signal.aborted) return;
    banner.innerHTML =
      esc(err.message) +
      (state.mode === 'semantic' ? ' <button class="text-btn" data-go="system">Review models</button>' : '');
    banner.classList.remove('hidden');
    $('search-meta-text').textContent = 'Search failed';
    if (!append) {
      $('results-list').innerHTML =
        '<div class="empty-state"><h2>Search unavailable</h2><p>Try again or search the local index by keyword.</p><button type="button" class="btn btn-secondary" id="search-retry">Try again</button></div>';
      $('search-retry').onclick = () => runSearch();
      $('load-more-wrap').classList.add('hidden');
    }
  } finally {
    if (searchRequest === controller) {
      $('results-list').removeAttribute('aria-busy');
      $('btn-load-more').disabled = false;
      document.querySelector('.search-submit').removeAttribute('aria-busy');
    }
  }
}

function renderResults(items, query) {
  const list = $('results-list');
  if (!items.length) {
    if (state.status && (state.status.roots || []).length === 0) {
      list.innerHTML = `
          <div class="empty-state">
            <h2>Choose a folder to start</h2>
            <p>Search filenames locally. Add a model when you want to search by meaning. CyberData leaves your original files untouched.</p>
            <button type="button" class="btn btn-primary" id="empty-add-folder-btn">Add folder</button>
          </div>`;
      $('empty-add-folder-btn')?.addEventListener('click', openAddFolderModal);
      return;
    }
    const filtered = !$('filter-clear').classList.contains('hidden');
    list.innerHTML = `
        <div class="empty-state">
          <h2>${filtered ? 'No matching documents' : state.status?.active_scans ? 'Scanning folders…' : 'No files to show'}</h2>
          <p>${filtered ? 'Try a shorter phrase or broaden your search.' : 'Check access and scan progress in Activity.'}</p>
          ${filtered ? '<button class="text-btn" id="empty-reset">Clear search and filters</button>' : '<button class="text-btn" data-go="activity">View activity</button>'}
        </div>`;
    if (filtered) $('empty-reset').onclick = () => $('filter-clear').click();
    return;
  }

  list.innerHTML = items
    .map((r) => {
      const hasScore = typeof r.semantic_score === 'number';
      const coverage =
        r.coverage_label === 'Cataloged, contents not inspected'
          ? r.index_state === 'unsupported'
            ? 'Preview unavailable'
            : 'Filename only'
          : r.coverage_label;
      const pct = hasScore ? Math.max(0, Math.min(100, Math.round(r.semantic_score * 100))) : 0;
      const scoreHTML = hasScore
        ? `
        <span class="score-readout">
          <span class="score-head">
            <span class="score-label">Cosine similarity</span>
            <span class="score-num">${r.semantic_score.toFixed(3)}</span>
          </span>
          <span class="score-bar-track"><span class="score-bar-fill" style="width:${pct}%"></span></span>
        </span>`
        : '';

      const context = resultContext(r);
      const excerpt = r.matched_excerpt || (query && (r.content_summary || r.title));
      const source = r.matched_excerpt ? 'Match' : r.content_summary ? 'AI summary' : 'Title';

      return `
        <button class="result-row" type="button" data-file-id="${esc(r.file_id)}" aria-label="Inspect ${esc(r.filename)} in ${esc(context)}">
          <span class="file-icon-box fam-${esc(r.file_family)}" aria-hidden="true">${familyIconSVG(r.file_family)}</span>
          <span class="result-main">
            <span class="result-filename">${highlighted(r.filename, query)}</span>
            <span class="result-path mono" title="${esc(context)}">${esc(context)}</span>
            ${excerpt ? `<span class="result-excerpt"><strong>${source}</strong> ${highlighted(excerpt, query)}</span>` : ''}
          </span>
          <span class="result-coverage" title="${esc(r.coverage_label)}">${esc(coverage)}</span>
          <span class="result-date" title="Modified ${fmtDate(r.modified_at)}">${fmtDate(r.modified_at)}<span class="mono">${fmtBytes(r.size_bytes)}</span></span>
          ${query ? `<span class="signal-strip">${scoreHTML}<span class="reason-badges">${(r.match_reasons || []).map(reasonBadgeHTML).join('')}</span></span>` : ''}
        </button>`;
    })
    .join('');

  list.classList.toggle('has-query', !!query);
  list.querySelectorAll('.result-row').forEach((row) => {
    row.onclick = () => openInspector(row.dataset.fileId);
    row.onkeydown = (event) => {
      if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
      event.preventDefault();
      (event.key === 'ArrowDown' ? row.nextElementSibling : row.previousElementSibling)?.focus();
    };
  });
}

// --- Inspector Drawer ---
async function openInspector(fileID) {
  const backdrop = $('drawer-backdrop');
  const drawer = $('inspector-drawer');
  const request = ++inspectorRequest;
  for (const b of drawer.querySelectorAll('.drawer-actions button,.tab-btn')) b.disabled = true;
  $('reader-controls').removeAttribute('data-loaded');
  if (drawer.classList.contains('hidden')) returnFocus = document.activeElement;
  state.activeFile = null;
  $('insp-filename').textContent = 'File details';
  $('insp-path').textContent = '';
  $('reader-controls').replaceChildren();
  $('source-reader').textContent = '';
  $('find-in-file-results').replaceChildren();
  document.querySelector('.app-shell').inert = true;
  document.body.classList.add('inspecting');
  backdrop.classList.remove('hidden');
  drawer.classList.remove('hidden');
  $('btn-close-drawer').focus();
  setDrawerTab('overview');
  $('dtab-overview').innerHTML = '<p class="muted-text" role="status">Loading file details…</p>';

  try {
    const det = await api(`/api/files/${encodeURIComponent(fileID)}`);
    if (request !== inspectorRequest) return;
    state.activeFile = det;
    for (const b of drawer.querySelectorAll('.drawer-actions button,.tab-btn')) b.disabled = false;
    $('btn-insp-reveal').classList.toggle('hidden', state.remote || state.status?.platform !== 'darwin');
    const media = ['audio', 'video', 'image'].includes(det.file.file_family) && !det.supported_selectors?.length;
    $('btn-insp-enrich').textContent = det.can_summarize
      ? det.file.file_family === 'video' ? 'Analyze frames' : 'Summarize with AI'
      : media ? 'Refresh metadata' : 'Index preview locally';
    const encrypted = det.file.facts?.processing_reason === 'encrypted';
    $('btn-insp-enrich').disabled = !!det.names_only || encrypted;
    $('btn-insp-enrich').title = encrypted
      ? 'Encrypted files cannot be previewed'
      : det.names_only
        ? 'This folder is set to filenames only'
        : '';
    $('tab-read').disabled = $('tab-find').disabled = encrypted || media;
    $('insp-filename').textContent = det.file.filename;
    $('insp-path').textContent = `${resultContext(det.file)} · Revision ${det.file.file_revision}`;
    renderInspectorOverview(det);
    setupSourceReader(det);
    pdf.inspect(det);
    $('find-in-file-results').innerHTML = '';
    $('find-in-file-input').value = $('search-input').value.trim();
  } catch (err) {
    if (request !== inspectorRequest) return;
    $('dtab-overview').innerHTML =
      `<p class="banner banner-warn" role="alert">${esc(err.message)}</p><button id="retry-inspect" class="btn btn-secondary">Try again</button>`;
    $('retry-inspect').onclick = () => openInspector(fileID);
  }
}

function closeInspector() {
  pdf.close();
  inspectorRequest++;
  document.querySelector('.app-shell').inert = false;
  document.body.classList.remove('inspecting');
  returnFocus?.focus({ preventScroll: true });
  $('drawer-backdrop').classList.add('hidden');
  $('inspector-drawer').classList.add('hidden');
  state.activeFile = null;
}

function setDrawerTab(tab) {
  document.querySelector('.drawer-body').scrollTop = 0;
  document.querySelectorAll('.tab-btn').forEach((b) => {
    b.classList.toggle('active', b.dataset.dtab === tab);
    b.setAttribute('aria-selected', b.dataset.dtab === tab);
    b.tabIndex = b.dataset.dtab === tab ? 0 : -1;
  });
  document.querySelectorAll('.dtab-panel').forEach((p) => p.classList.toggle('active', p.id === `dtab-${tab}`));
}

function mediaTime(ms) {
  const seconds = Math.floor(ms / 1000);
  const two = (n) => String(n).padStart(2, '0');
  const hours = seconds >= 3600 ? Math.floor(seconds / 3600) + ':' : '';
  const fraction = ms % 1000 ? '.' + String(ms % 1000).padStart(3, '0').replace(/0+$/, '') : '';
  return hours + two(Math.floor(seconds / 60) % 60) + ':' + two(seconds % 60) + fraction;
}

function renderInspectorOverview(det) {
  const f = det.file;
  const sa = det.sample;
  const su = det.summary;
  const insights = pdf.indexedInsights(su?.generated?.pages);

  const fields = (rows) =>
    `<dl class="kv-grid">${rows
      .map(
        ([label, value, mono]) =>
          `<dt class="kv-key">${esc(label)}</dt><dd class="kv-val${mono ? ' mono' : ''}">${esc(value)}</dd>`
      )
      .join('')}</dl>`;
  const visualStatus = {
    identified: 'Embedded metadata or filename is descriptive. Automatic visual analysis was skipped.',
    no_decoder: 'Set sampling.ffmpeg_path to a local FFmpeg executable to enable optional visual previews.',
    no_vision: 'Visual analysis needs an image-capable summarizer with content permission for this folder.',
    unavailable: 'No usable visual preview within the processing limits. The metadata is searchable.',
    retry_jpeg: 'The next scan can retry this preview with an approved vision model.',
    jpeg_limit: 'JPEG preview exceeded the source read limit or 40 megapixels. The photo metadata is searchable.',
  };
  const factLabels = {
    view_box: 'View box',
    duration_ms: 'Duration',
    sample_rate_hz: 'Audio sample rate',
    bit_depth: 'Bit depth',
    bitrate_kbps: 'Bitrate',
    has_cover_art: 'Embedded cover art',
    album_artist: 'Album artist',
    track_number: 'Track',
    disc_number: 'Disc',
    lens_model: 'Lens',
    captured_at: 'Captured (camera time)',
    ocr_pages: 'Legacy OCR pages',
    vlm_model: 'Vision model',
    vlm_pages: 'AI-analyzed pages',
    text_pages: 'Text-layer pages',
    needs_vision: 'Vision analysis needed',
  };
  const factValue = (k, v) => {
    if (k === 'duration_ms') return mediaTime(v);
    if (k === 'sample_rate_hz') return v + ' Hz';
    if (k === 'bit_depth') return v + '-bit';
    if (k === 'bitrate_kbps') return v + ' kbps';
    if (typeof v === 'boolean') return v ? 'Yes' : 'No';
    if (Array.isArray(v)) return v.join(', ');
    return typeof v === 'object' ? JSON.stringify(v) : v;
  };
  const { processing_reason, visual_status, frame_times_ms, ...details } = f.facts || {};
  const facts = [];
  if (details.width && details.height) {
    facts.push(['Dimensions', details.width + ' × ' + details.height]);
    delete details.width;
    delete details.height;
  }
  if (details.codecs?.length === 1 && [details.video_codec, details.audio_codec].includes(details.codecs[0]))
    delete details.codecs;
  for (const [key, value] of Object.entries(details)) {
    if (value == null || value === '' || (Array.isArray(value) && !value.length)) continue;
    facts.push([factLabels[key] || titleCase(key), factValue(key, value)]);
  }
  const topics = [
    ...new Set(
      [su?.generated?.keywords, su?.generated?.topics].flatMap((items) => (Array.isArray(items) ? items : []))
    ),
  ];
  const vectors = [det.has_filename_vector && 'Filename', det.has_summary_vector && 'Summary'].filter(Boolean);
  const properties = [
    ['Type', f.mime_type || titleCase(f.file_family)],
    ['Size', fmtBytes(f.size_bytes)],
    ['Modified', new Date(det.modified_at_rfc).toLocaleString()],
    ['Added', new Date(det.first_seen_at_rfc).toLocaleString()],
    ['Location', f.absolute_path, true],
    ['File ID', f.file_id, true],
    ['Revision', f.file_revision],
  ];
  $('dtab-overview').innerHTML = `
    <section class="insp-section">
      <h3>Search coverage</h3>
      ${fields([
        ['Preview', det.coverage_label],
        ...(frame_times_ms?.length ? [['Frame times', frame_times_ms.map(mediaTime).join(' · ')]] : []),
        ...(visualStatus[visual_status] ? [['Visual analysis', visualStatus[visual_status]]] : []),
        ...(sa
          ? [
              [
                'Method',
                {
                  mp4_metadata: 'MP4 / QuickTime headers',
                  matroska_metadata: 'Matroska / WebM headers',
                  audio_metadata: 'Audio tags and headers',
                  avi_metadata: 'AVI headers',
                  asf_metadata: 'WMV / ASF headers',
                  mpegts_metadata: 'MPEG-TS / M2TS headers',
                  mpegps_metadata: 'MPEG program stream headers',
                  flv_metadata: 'FLV headers',
                  ogg_metadata: 'Ogg media headers',
                  raw_metadata: 'Camera RAW EXIF headers',
                  nfo_metadata: 'NFO media sidecar',
                  xmp_metadata: 'XMP photo sidecar',
                  video_frames: 'Video headers and selected frames',
                  svg_labels: 'SVG text and labels',
                  svg_metadata: 'SVG metadata',
                  image_metadata: 'Image headers',
                  image_preview: 'Downscaled image',
                  zip_directory: 'Archive directory only',
                  '7z_header': 'Archive header only',
                  iwork_metadata: 'Document metadata only',
                  sqlite_header: 'Database header only',
                  swf_header: 'Media header only',
                  pdf_text: 'Embedded PDF text',
                  pdf_text_v2: 'Embedded PDF text',
                  pdf_ocr: 'Legacy OCR',
                  pdf_mixed: 'Embedded text and legacy OCR',
                  pdf_vlm: 'Vision model analysis and transcription',
                  pdf_vlm_mixed: 'Embedded text and vision model analysis',
                }[sa.sample_method] || titleCase(sa.sample_method || sa.method || 'Unknown'),
              ],
              ['Source read', fmtBytes(sa.source_bytes_read) + (sa.sample_tokens ? ` · ${sa.sample_tokens} estimated tokens` : '')],
            ]
          : []),
        ['Semantic search', vectors.join(' · ') || 'No embeddings'],
        ['Index state', titleCase(processing_reason || f.index_state)],
      ])}
      ${det.names_only ? '<p class="muted-text">Automatic previews are off for this folder.</p>' : ''}
      ${f.facts?.processing_reason === 'encrypted' ? '<p class="muted-text">The file is encrypted. To make its contents searchable, add an unlocked copy to a watched folder.</p>' : ''}
    </section>
    ${
      su
        ? `<section class="insp-section">
      <h3>${su.summary_prompt_version === 'media-metadata-v1' ? 'Metadata summary' : 'AI summary'} <span class="muted-text">${esc(su.summary_model === 'local-metadata' ? 'Extracted locally' : su.summary_model)}</span></h3>
      <p class="summary-text">${esc(su.content_summary)}</p>
      ${insights || (topics.length ? `<p class="muted-text">${topics.map(esc).join(' · ')}</p>` : '')}
      ${det.supported_selectors?.length
        ? '<button type="button" class="text-btn" id="verify-source">Check against the source</button>'
        : sa?.sample_method === 'video_frames'
          ? '<p class="muted-text">This description covers selected frames only. Open the original to verify the scene or audio.</p>'
          : ''}
    </section>`
        : ''
    }
    ${facts.length ? `<section class="insp-section"><h3>Extracted details</h3>${fields(facts)}</section>` : ''}
    <section class="insp-section"><h3>File information</h3>${fields(properties)}</section>`;
  if ($('verify-source')) $('verify-source').onclick = () => $('tab-read').click();
}

function setupSourceReader(det) {
  const ctrl = $('reader-controls');
  const out = $('source-reader');
  const sels = det.supported_selectors || [];
  if (!sels.length) {
    ctrl.innerHTML = '<span class="muted-text">Text range reading is not supported for this binary format.</span>';
    out.textContent =
      state.status?.platform === 'darwin'
        ? 'Use Reveal in Finder to open the original file.'
        : 'Open the original file with a compatible app.';
    return;
  }
  const kind = sels[0];
  const defaultCount = kind === 'pages' ? 2 : kind === 'slides' ? 3 : 40;
  const sheets = det.file.facts?.sheet_names || [];
  const sheetHTML =
    kind === 'rows' && sheets.length
      ? `<select id="reader-sheet" class="select-input" aria-label="Worksheet">${sheets.map((s) => `<option value="${esc(s)}">${esc(s)}</option>`).join('')}</select>`
      : '';

  ctrl.innerHTML = `
      <span>${esc(titleCase(kind))}</span>
      ${sheetHTML}
      <label class="muted-text">Start <input type="number" id="reader-start" class="ext-input mono" value="1" min="1"></label>
      <label class="muted-text">Count <input type="number" id="reader-count" class="ext-input mono" value="${defaultCount}" min="1" max="${kind === 'pages' ? 5 : 200}"></label>
      <button type="button" class="btn btn-primary btn-sm" id="btn-reader-load">Read</button>
      <button type="button" class="btn btn-secondary btn-sm hidden" id="btn-reader-prev">Previous</button>
      <button type="button" class="btn btn-secondary btn-sm hidden" id="btn-reader-next">Next</button>`;

  out.textContent = 'Choose a range and select Read to open the file.';
  const loadRange = async (startVal, countVal, sheetVal) => {
    const request = ++readerRequest;
    $('btn-reader-next').classList.add('hidden');
    const prev = $('btn-reader-prev');
    prev.classList.toggle('hidden', startVal <= 1);
    prev.onclick = () => {
      $('reader-start').value = Math.max(1, startVal - countVal);
      loadRange(Number($('reader-start').value), countVal, sheetVal);
    };
    ctrl.dataset.loaded = 'true';
    out.scrollTop = 0;
    out.textContent = 'Reading source…';
    try {
      const res = await api(`/api/files/${encodeURIComponent(det.file.file_id)}/read`, {
        method: 'POST',
        body: JSON.stringify({
          file_revision: det.file.file_revision,
          selector: { kind, start: startVal, count: countVal, sheet: sheetVal || '' },
        }),
      });
      if (request !== readerRequest || state.activeFile !== det) return;
      out.textContent = [res.content || 'No text in this range.', ...(res.warnings || [])].join('\n\n');
      const nextBtn = $('btn-reader-next');
      if (res.next_selector) {
        nextBtn.classList.remove('hidden');
        nextBtn.onclick = () => {
          $('reader-start').value = res.next_selector.start;
          loadRange(res.next_selector.start, res.next_selector.count, res.next_selector.sheet);
        };
      } else {
        nextBtn.classList.add('hidden');
      }
    } catch (err) {
      if (request === readerRequest && state.activeFile === det) out.textContent = err.message;
    }
  };

  $('btn-reader-load').onclick = () => {
    if (!$('reader-start').reportValidity() || !$('reader-count').reportValidity()) return;
    const s = parseInt($('reader-start').value, 10) || 1;
    const c = parseInt($('reader-count').value, 10) || defaultCount;
    const sh = $('reader-sheet')?.value || '';
    loadRange(s, c, sh);
  };
}

// --- Folders View ---
function monitoringLabel(watch) {
  const count = `${watch.watched.toLocaleString()} of ${watch.total.toLocaleString()} directories`;
  switch (watch.state) {
    case 'live':
      return `<span><strong class="live">Live monitoring</strong> · ${watch.total === 1 ? '1 directory' : count} (100%)</span>`;
    case 'partial':
      return `<span class="warn-text">Partial monitoring · ${watch.watched === watch.total ? 'Some directories could not be checked' : count + ' watched'}. Periodic checks are active.</span>`;
    case 'unavailable':
      return '<span class="warn-text">Live monitoring unavailable · Periodic checks only</span>';
    case 'offline':
      return '<span class="warn-text">Monitoring resumes when the folder reconnects</span>';
    case 'paused':
      return '<span>Monitoring and checks paused</span>';
    default:
      return '<span>Starting live monitoring…</span>';
  }
}

function checkFrequency(check) {
  const name = check.profile === 'realtime' ? 'Real-time' : titleCase(check.profile);
  const minutes = check.interval_minutes;
  const interval = minutes % 60 === 0 ? `${minutes / 60} hr` : `${minutes} min`;
  return `${esc(name)} · Every ${interval}`;
}

function updateCheckTimes(container) {
  const now = Date.now();
  for (const el of container.querySelectorAll('[data-check-time]')) {
    const stamp = Number(el.dataset.checkTime);
    if (!stamp) continue;
    const next = el.hasAttribute('data-next');
    const minutes = (stamp - now) / 60000;
    if (next && minutes <= 0) el.textContent = 'Due now';
    else if (Math.abs(minutes) >= 60) el.textContent = localTime(stamp);
    else if (next) el.textContent = `In ${Math.ceil(minutes)} min`;
    else el.textContent = minutes > -1 ? 'Just now' : `${Math.floor(-minutes)} min ago`;
  }
}

function editCheck(st) {
  const dialog = $('modal-check');
  $('check-folder').textContent = st.label;
  $('check-profile').value = st.check.profile;
  $('check-minutes').value = st.check.interval_minutes;
  const setFields = () => {
    const profile = $('check-profile').value;
    $('check-minutes').disabled = profile !== 'custom';
    $('check-custom').classList.toggle('hidden', profile !== 'custom');
    $('check-balanced').classList.toggle('hidden', profile !== 'balanced');
    $('check-automatic').classList.toggle('hidden', profile !== 'automatic');
  };
  $('check-profile').onchange = setFields;
  setFields();
  const form = $('check-form');
  const submit = async (event) => {
    event.preventDefault();
    const save = form.querySelector('[type="submit"]');
    if (save.disabled) return;
    const body = { profile: $('check-profile').value };
    if (body.profile === 'custom') body.interval_minutes = $('check-minutes').valueAsNumber;
    save.disabled = true;
    try {
      await api(`/api/folders/${encodeURIComponent(st.root_id)}/check-profile`, {
        method: 'PUT',
        body: JSON.stringify(body),
      });
      if (form.onsubmit === submit) dialog.close();
      toast(`Updated periodic checks for ${st.label}`);
      await refreshStatus();
      if (state.view === 'folders') await loadFolders();
    } catch (err) {
      toast(err.message, 'err');
    } finally {
      save.disabled = false;
    }
  };
  form.onsubmit = submit;
  dialog.showModal();
}

async function loadFolders(background = false) {
  const request = ++folderRequest;
  const cont = $('folders-container');
  const banner = $('folders-model-banner');
  const needsAccess = state.status?.roots?.some((r) => r.health === 'offline' || r.health === 'degraded');
  banner.classList.toggle('hidden', !needsAccess);
  if (needsAccess) {
    const macLocal = !state.remote && state.status?.platform === 'darwin';
    const hasPerm = state.status?.roots?.some((r) => r.health === 'offline' && r.offline_reason === 'root_permission_denied');
    banner.innerHTML = hasPerm
      ? 'macOS blocked access to one or more folders. Restore permission and click Retry access on the folder — no need to remove or re-add it.' +
        (macLocal ? ' <button type="button" class="text-btn" data-open-privacy>Open Privacy Settings</button>' : '')
      : 'Some folders could not be scanned. Reconnect the folder or check permissions below — no need to remove or re-add it. <button class="text-btn" data-go="activity">View activity</button>';
    banner.querySelector('[data-open-privacy]')?.addEventListener('click', openPrivacySettings);
  }

  try {
    const data = await api('/api/folders');
    if (request !== folderRequest) return;
    const folders = data.folders || [];
    const hash = JSON.stringify([state.status?.config_revision, folders]);
    updateCheckTimes(cont);
    if (
      background &&
      (foldersHash === hash ||
        cont.contains(document.activeElement) ||
        cont.querySelector('details[open]') ||
        [...cont.querySelectorAll('input[type=text]')].some((el) => el.value))
    )
      return;
    foldersHash = hash;
    if (!folders.length) {
      cont.innerHTML = `
          <div class="empty-state">
            <h2>Choose your first folder</h2>
            <p>Choose a folder on the computer running CyberData. Every eligible file is checked locally. You control which models can receive previews.</p>
            <button type="button" class="btn btn-primary" id="folders-empty-add">Add folder</button>
          </div>`;
      $('folders-empty-add')?.addEventListener('click', openAddFolderModal);
      return;
    }

    cont.innerHTML = folders
      .map((fd) => {
        const st = fd.stats;
        const { check, watch } = st;
        const fnPct = st.total_files ? Math.round((st.filename_vectors / st.total_files) * 100) : 0;
        const plans = fd.curation_plans || [];
        // Prioritize actionable recommendations first (label_selected, extract_titles, then names_only)
        const sortedPlans = [...plans].sort((a, b) => {
          const order = { label_selected: 0, extract_titles: 1, names_only: 2 };
          return (order[a.action] ?? 3) - (order[b.action] ?? 3);
        });

        const plansHTML = sortedPlans.length
          ? sortedPlans
              .map((p) => {
                const bClass =
                  p.action === 'label_selected'
                    ? 'badge-accent'
                    : p.action === 'extract_titles'
                      ? 'badge-info'
                      : '';
                const label =
                  p.action === 'label_selected'
                    ? 'Label selected'
                    : p.action === 'extract_titles'
                      ? 'Extract titles'
                      : 'No AI summary';
                return `<div class="plan-row"><span class="badge ${bClass}">${label}</span><span class="plan-reason">${esc(p.reason)}</span></div>`;
              })
              .join('')
          : '<p class="muted-text">No recommendations yet. Configure a summarizer and allow filename access to get started.</p>';

        const exChips = (fd.exclusions || [])
          .map(
            (ex) => `
          <span class="ex-chip mono">
            ${esc(ex.relative_path)}
            ${ex.cleanup_state === 'pending' ? '<span class="badge badge-warn">cleaning</span>' : ''}
            <button type="button" data-remove-ex="${esc(ex.exclusion_id)}" aria-label="Include ${esc(ex.relative_path)}" title="Include this subfolder" ${ex.cleanup_state === 'pending' ? 'disabled' : ''}><svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8"><path d="m6 6 12 12m0-12L6 18"/></svg></button>
          </span>`
          )
          .join('');

        const healthBadge =
          st.health === 'offline'
            ? st.offline_reason === 'root_permission_denied'
              ? 'Permission needed'
              : st.offline_reason === 'mount_changed'
                ? 'Reconnect needed'
                : 'Offline'
            : titleCase(st.health);
        const macLocal = !state.remote && state.status?.platform === 'darwin';
        const recoveryHTML =
          st.health === 'offline'
            ? `<div class="folder-recovery banner banner-warn">
                <span>${
                  st.offline_reason === 'root_permission_denied'
                    ? macLocal
                      ? 'macOS blocked access to this folder (common after a system or app update). Allow CyberData in Privacy &amp; Security → Files and Folders, then retry access — your index stays intact.'
                      : 'Permission denied for this folder. Restore read access and retry — your index stays intact.'
                    : st.offline_reason === 'mount_changed'
                      ? 'This drive or cloud storage mount changed (common after a restart or update). Reconnect to resume indexing without losing your existing index.'
                      : 'This folder could not be reached. Reconnect the drive or check access, then retry.'
                }</span>
                <div class="folder-recovery-actions">
                  ${st.offline_reason === 'root_permission_denied' && macLocal ? '<button type="button" class="btn btn-secondary btn-sm" data-open-privacy>Open Privacy Settings</button>' : ''}
                  <button type="button" class="btn btn-primary btn-sm" data-reconnect-root="${esc(st.root_id)}" data-root-label="${esc(st.label)}">${st.offline_reason === 'mount_changed' ? 'Reconnect folder' : 'Retry access'}</button>
                </div>
              </div>`
            : '';

        return `
          <div class="folder-panel" data-root-id="${esc(st.root_id)}">
            <div class="folder-top">
              <div class="folder-title-wrap">
                <div class="folder-name-row">
                  ${folderIcon}<h2>${esc(st.label)}</h2>
                  <span class="badge ${st.health === 'ready' ? 'badge-accent' : 'badge-warn'}">${esc(healthBadge)}</span>
                  ${fd.names_only ? '<span class="badge badge-warn">Names only override</span>' : ''}
                </div>
                <div class="folder-path mono">${esc(st.absolute_path)}</div>
              </div>
              <div class="folder-actions">
                <button type="button" class="btn btn-secondary btn-sm" data-search-folder="${esc(st.root_id)}">Search folder</button>
                <button type="button" class="btn btn-secondary btn-sm" data-scan-root="${esc(st.root_id)}" ${state.status?.indexing_paused ? 'disabled' : ''}>${fd.latest_scan?.status === 'running' ? 'View scan' : 'Scan now'}</button>
                <button type="button" class="icon-btn" data-remove-root="${esc(st.root_id)}" data-root-label="${esc(st.label)}" aria-label="Remove ${esc(st.label)} from CyberData" title="Remove from CyberData">
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true"><path d="M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7"/></svg>
                </button>
              </div>
            </div>
            ${recoveryHTML}

            <div class="folder-monitoring">
              ${monitoringLabel(watch)}
              <span class="check-frequency">
                ${checkFrequency(check)}
                <button type="button" class="text-btn" data-edit-check="${esc(st.root_id)}" aria-label="Change frequency for ${esc(st.label)}">Change frequency</button>
              </span>
            </div>
            <div class="folder-metrics">
              <div><span class="fmetric-label">Files indexed</span><span class="fmetric-val">${st.total_files.toLocaleString()}</span></div>
              <div><span class="fmetric-label">Semantic filenames</span><span class="fmetric-val">${st.filename_vectors.toLocaleString()} (${fnPct}%)</span></div>
              <div><span class="fmetric-label">File previews</span><span class="fmetric-val">${st.samples_count.toLocaleString()}</span></div>
              <div><span class="fmetric-label">AI summaries</span><span class="fmetric-val">${st.summaries_count.toLocaleString()}${st.summaries_count ? ' · ' + st.summary_vectors.toLocaleString() + ' embedded' : ''}</span></div>
              <div><span class="fmetric-label">Last checked</span><span class="fmetric-val" data-check-time="${check.last_checked_at || ''}" title="${localTime(check.last_checked_at)}">—</span></div>
              <div><span class="fmetric-label">Next check</span><span class="fmetric-val" data-next data-check-time="${watch.checking ? '' : check.next_check_at || ''}" title="${localTime(check.next_check_at)}">${watch.state === 'paused' ? 'Paused' : watch.checking ? 'Checking…' : '—'}</span></div>
              <div><span class="fmetric-label">Last full scan</span><span class="fmetric-val">${localTime(st.last_complete_scan_at)}</span></div>
              <div><span class="fmetric-label">Next full scan</span><span class="fmetric-val">${localTime(st.next_scan_at)}</span></div>
            </div>

            <div class="folder-toggles">
              <span class="muted-text">Model access · <button class="text-btn" data-go="system">Manage models</button></span>
              ${activeModels(state.status)
                .map((model) => {
                  const granted = fd.grants.some(
                    (g) => g.profile_rowid === model.profile_rowid && g.max_payload === 'selected_content'
                  );
                  const content =
                    model.role === 'summarizer'
                      ? model.options?.modalities?.includes('image')
                        ? 'images and document previews for analysis and transcription'
                        : 'selected text previews'
                      : 'AI summaries';
                  return `<label class="checkbox-row">
                  <input type="checkbox" data-toggle-content="${esc(st.root_id)}" data-profile="${model.profile_rowid}" ${granted ? 'checked' : ''} ${fd.names_only ? 'disabled' : ''}>
                  <span>Allow ${esc(routeLabel(state.status, model))} to receive ${content}
                    <small class="model-route">${esc(model.model_id)} · ${esc(model.endpoint)}</small>
                  </span>
                </label>`;
                })
                .join('')}
              <label class="checkbox-row">
                <input type="checkbox" data-toggle-names-only="${esc(st.root_id)}" ${fd.names_only ? 'checked' : ''}>
                <span>Filenames only. Skip automatic reads and model calls.</span>
              </label>
            </div>

            <details class="curator-section">
              <summary class="curator-head">
                <h3>Curation details</h3>
                <span class="muted-text">${plans.length} group${plans.length === 1 ? '' : 's'}</span>
              </summary>
              <p class="muted-text">These recommendations guide AI summaries. Every eligible file still gets a local check unless you choose filenames only.</p>
              <div class="plan-list">${plansHTML}</div>
            </details>

            <div class="exclusions-section">
              <strong style="font-size:0.84rem">Excluded subfolders</strong>
              <form class="exclusion-form" data-ex-form="${esc(st.root_id)}">
                <input type="text" class="text-input mono" aria-label="Subfolder to exclude" placeholder="e.g. Backups/Old" required>
                <button type="submit" class="btn btn-secondary btn-sm">Exclude folder</button>
              </form>
              <div class="exclusion-chips">${exChips || '<span class="muted-text">No subfolders excluded.</span>'}</div>
            </div>
          </div>`;
      })
      .join('');

    updateCheckTimes(cont);
    cont.querySelectorAll('[data-edit-check]').forEach((button, index) => {
      button.onclick = () => editCheck(folders[index].stats);
    });
    bindFolderEvents(cont);
    cont
      .querySelectorAll('[data-scan-root],[data-reconnect-root],[data-remove-root],[data-toggle-content],[data-toggle-names-only]')
      .forEach((el) => {
        const key = el.tagName === 'INPUT' ? 'onchange' : 'onclick';
        const handler = el[key];
        el[key] = async () => {
          el.disabled = true;
          try {
            await handler();
          } catch (err) {
            if (el.tagName === 'INPUT') el.checked = !el.checked;
            toast(err.message, 'err');
          } finally {
            el.disabled = false;
          }
        };
      });
  } catch (err) {
    if (!background && request === folderRequest) {
      foldersHash = null;
      cont.innerHTML = `<div class="banner banner-warn">${esc(err.message)}</div>`;
    }
  }
}

function bindFolderEvents(cont) {
  cont.querySelectorAll('[data-search-folder]').forEach((btn) => {
    btn.onclick = async () => {
      await refreshStatus();
      if (!state.status?.roots?.some((r) => r.root_id === btn.dataset.searchFolder)) {
        toast('This folder is no longer available.', 'err');
        return;
      }
      $('search-form').reset();
      $('filter-root').value = btn.dataset.searchFolder;
      switchView('search');
      $('search-input').focus();
    };
  });

  cont.querySelectorAll('[data-scan-root]').forEach((btn) => {
    btn.onclick = async () => {
      if (btn.textContent !== 'View scan')
        await api(`/api/folders/${encodeURIComponent(btn.dataset.scanRoot)}/scan`, { method: 'POST' });
      ops.selectFilter('scans', btn.dataset.scanRoot);
      switchView('activity');
      refreshStatus();
    };
  });

  cont.querySelectorAll('[data-reconnect-root]').forEach((btn) => {
    btn.onclick = async () => {
      await api(`/api/folders/${encodeURIComponent(btn.dataset.reconnectRoot)}/reconnect`, { method: 'POST' });
      toast(`Reconnected "${btn.dataset.rootLabel}". Scanning now.`);
      await refreshStatus();
      await loadFolders();
    };
  });

  cont.querySelectorAll('[data-open-privacy]').forEach((btn) => {
    btn.onclick = openPrivacySettings;
  });

  cont.querySelectorAll('[data-remove-root]').forEach((btn) => {
    btn.onclick = async () => {
      const label = btn.dataset.rootLabel;
      if (
        !confirm(
          `Remove "${label}" from CyberData?\n\nStops watching, removes its dedicated schedules and hides its files from search immediately. Your files stay untouched on disk.`
        )
      )
        return;
      await api(`/api/folders/${encodeURIComponent(btn.dataset.removeRoot)}`, { method: 'DELETE' });
      toast(`Removed "${label}" from search`);
      loadFolders();
      refreshStatus();
    };
  });

  cont.querySelectorAll('[data-toggle-content]').forEach((chk) => {
    chk.onchange = async () => {
      await api(`/api/folders/${encodeURIComponent(chk.dataset.toggleContent)}/permission`, {
        method: 'POST',
        body: JSON.stringify({ allow_content: chk.checked, profile_rowid: Number(chk.dataset.profile) }),
      });
      toast(chk.checked ? 'Model access updated' : 'This model can now receive only names and metadata');
      loadFolders();
    };
  });

  cont.querySelectorAll('[data-toggle-names-only]').forEach((chk) => {
    chk.onchange = async () => {
      await api(`/api/folders/${encodeURIComponent(chk.dataset.toggleNamesOnly)}/override`, {
        method: 'POST',
        body: JSON.stringify({ relative_folder: '', names_only: chk.checked }),
      });
      toast(chk.checked ? 'Folder pinned to filenames only' : 'Automatic processing resumed');
      loadFolders();
    };
  });

  cont.querySelectorAll('[data-ex-form]').forEach((form) => {
    form.onsubmit = async (e) => {
      e.preventDefault();
      const inp = form.querySelector('input');
      try {
        await api(`/api/folders/${encodeURIComponent(form.dataset.exForm)}/exclusions`, {
          method: 'POST',
          body: JSON.stringify({ relative_path: inp.value.trim() }),
        });
        inp.value = '';
        toast('Subfolder excluded from search immediately');
        loadFolders();
      } catch (err) {
        toast(err.message, 'err');
      }
    };
  });

  cont.querySelectorAll('[data-remove-ex]').forEach((btn) => {
    btn.onclick = async () => {
      try {
        await api(`/api/exclusions/${encodeURIComponent(btn.dataset.removeEx)}`, { method: 'DELETE' });
        toast('Exclusion removed; rescan scheduled');
        loadFolders();
      } catch (err) {
        toast(err.message, 'err');
      }
    };
  });
}

// --- Add Folder Browser Modal ---
async function openAddFolderModal() {
  const dlg = $('modal-add-folder');
  $('add-folder-form').reset();
  $('folder-allow-content').disabled = !activeModels(state.status).length;
  $('folder-names-only').onchange = (e) => {
    $('folder-allow-content').disabled = e.target.checked || !activeModels(state.status).length;
    if (e.target.checked) $('folder-allow-content').checked = false;
  };
  dlg.showModal();
  await browseHostFS(state.browsePath || '');
}

async function openPrivacySettings() {
  try {
    await api('/api/system/privacy-settings', { method: 'POST' });
    toast('Opened macOS Privacy & Security → Files and Folders.');
  } catch (err) {
    toast(err.message, 'err');
  }
}

let browseRequest = 0;
async function browseHostFS(targetPath) {
  const request = ++browseRequest;
  const input = $('folder-path-input');
  input.value = targetPath;
  $('btn-browse-up').disabled = true;
  $('btn-confirm-add-folder').disabled = true;
  const list = $('browser-list');
  const shortcuts = $('browser-shortcuts');
  list.innerHTML = '<div class="muted-text" style="padding:10px">Loading directories…</div>';
  try {
    const res = await api(`/api/fs/browse?path=${encodeURIComponent(targetPath)}`);
    if (request !== browseRequest) return;
    state.browsePath = res.path;
    $('btn-confirm-add-folder').disabled = false;
    $('browser-host').textContent = res.hostname || 'localhost';
    $('folder-path-input').value = res.path;
    $('btn-browse-up').disabled = !res.parent;
    $('btn-browse-up').onclick = () => res.parent && browseHostFS(res.parent);

    if (res.shortcuts?.length) {
      shortcuts.classList.remove('hidden');
      shortcuts.innerHTML = res.shortcuts
        .map(
          (s) => `
          <button type="button" class="shortcut-chip${s.path === res.path ? ' active' : ''}" data-bpath="${esc(s.path)}" title="${esc(s.path)}">
            ${esc(s.name)}${s.already_root ? ' · Watched' : ''}
          </button>`
        )
        .join('');
      shortcuts.querySelectorAll('.shortcut-chip').forEach((b) => {
        b.onclick = () => browseHostFS(b.dataset.bpath);
      });
    } else {
      shortcuts.classList.add('hidden');
      shortcuts.replaceChildren();
    }

    if (!res.entries || !res.entries.length) {
      list.innerHTML =
        '<div class="muted-text" style="padding:10px">No subdirectories here. You can add this folder directly.</div>';
      return;
    }
    list.innerHTML = res.entries
      .map(
        (e) => `
        <button type="button" class="browser-entry" data-bpath="${esc(e.path)}"${e.is_link && e.target ? ` title="Links to ${esc(e.target)}"` : ''}>
          ${folderIcon}<span>${esc(e.name)}</span>
          ${e.is_link ? '<span class="badge">Link</span>' : ''}
          ${e.already_root ? '<span class="badge badge-accent">Watched</span>' : ''}
          <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.6"><path d="m9 5 7 7-7 7"/></svg>
        </button>`
      )
      .join('');
    list.querySelectorAll('.browser-entry').forEach((b) => {
      b.onclick = () => browseHostFS(b.dataset.bpath);
    });
  } catch (err) {
    if (request !== browseRequest) return;
    if (state.browsePath && state.browsePath !== targetPath) {
      $('btn-browse-up').disabled = false;
      $('btn-browse-up').onclick = () => browseHostFS(state.browsePath);
    }
    const macPerm = err.code === 'root_permission_denied' && !state.remote && state.status?.platform === 'darwin';
    list.innerHTML = `<div class="banner banner-warn" style="margin:6px">
      <span>${esc(err.message)}</span>
      ${macPerm ? '<div class="folder-recovery-actions"><button type="button" class="btn btn-secondary btn-sm" id="browse-open-privacy">Open Privacy Settings</button><button type="button" class="btn btn-secondary btn-sm" id="browse-retry">Try again</button></div>' : ''}
    </div>`;
    $('browse-open-privacy')?.addEventListener('click', openPrivacySettings);
    $('browse-retry')?.addEventListener('click', () => browseHostFS(targetPath));
  }
}

// --- AI Connect View ---
function renderConnectView(refresh = false) {
  const st = state.status;
  const offline = !st?.binary_path || !st?.socket_path || !$('offline-banner').classList.contains('hidden');
  agents.update(offline, refresh);
  $('btn-copy-mcp').disabled = offline;
  $('mcp-socket-badge').textContent = offline ? 'Disconnected' : 'Local service connected';
  $('mcp-socket-badge').className = 'badge ' + (offline ? 'badge-warn' : 'badge-accent');
  if (offline) {
    $('mcp-snippet-code').textContent = '';
    $('mcp-client-note').textContent = 'Reconnect to CyberData to get the current client configuration.';
    for (const key of ['binary-path', 'socket-path'])
      $('connect-' + key).textContent = 'Unavailable';
    return;
  }
  const bin = st.binary_path,
    sock = st.socket_path;
  const windows = st.platform === 'windows';
  const shellQuote = (value) => "'" + value.replaceAll("'", windows ? "''" : "'\\''") + "'";
  $('connect-binary-path').textContent = bin;
  $('connect-socket-path').textContent = sock;

  const terminal = windows ? 'PowerShell' : 'Terminal';
  $('mcp-format').textContent = { hermes: 'YAML', codex: terminal, 'claude-code': terminal, 'claude-desktop': 'JSON' }[
    state.activeMCPClient
  ];
  const noteEl = $('mcp-client-note');
  const codeEl = $('mcp-snippet-code');

  if (state.activeMCPClient === 'hermes') {
    noteEl.innerHTML = 'Add this to your Hermes Agent profile in <code>config.yaml</code>.';
    codeEl.textContent = `mcp_servers:\n  cyberdata:\n    command: ${JSON.stringify(bin)}\n    args: [mcp, stdio, --socket, ${JSON.stringify(sock)}]\n    sampling:\n      enabled: false`;
  } else if (state.activeMCPClient === 'codex') {
    noteEl.textContent = 'Run this command in your terminal to configure Codex for this user.';
    codeEl.textContent = `codex mcp add cyberdata -- ${shellQuote(bin)} mcp stdio --socket ${shellQuote(sock)}`;
  } else if (state.activeMCPClient === 'claude-code') {
    noteEl.textContent = 'Run this command in your terminal.';
    codeEl.textContent = `claude mcp add --scope user --transport stdio cyberdata -- ${shellQuote(bin)} mcp stdio --socket ${shellQuote(sock)}`;
  } else {
    noteEl.innerHTML = 'Add this to <code>claude_desktop_config.json</code>.';
    codeEl.textContent = JSON.stringify(
      {
        mcpServers: {
          cyberdata: {
            command: bin,
            args: ['mcp', 'stdio', '--socket', sock],
          },
        },
      },
      null,
      2
    );
  }
}

// --- System & Models View ---
async function loadSystemView() {
  const request = ++systemRequest;
  if (state.status) renderSystemTelemetry(state.status);
  const [mc, aud] = await Promise.allSettled([api('/api/models'), api('/api/audit')]);
  if (request !== systemRequest) return;
  if (mc.status === 'fulfilled') models.render(mc.value);
  else {
    $('btn-add-model').disabled = true;
    $('models-list').innerHTML =
      '<p class="warn-text">Could not load models. <button id="reload-profiles" class="text-btn">Try again</button></p>';
    $('reload-profiles').onclick = loadSystemView;
  }
  if (aud.status === 'fulfilled') renderAuditTable(aud.value.events || []);
  else $('audit-tbody').innerHTML = '<tr><td colspan="5" class="warn-text">Could not load history.</td></tr>';
}

function renderSystemTelemetry(st) {
  $('tel-files').textContent = st.total_files.toLocaleString();
  $('tel-fn-vecs').textContent = st.total_filename_vectors.toLocaleString();
  $('tel-sum-vecs').textContent = st.total_summary_vectors.toLocaleString();
  $('tel-queue').textContent = String((st.queue?.queued || 0) + (st.queue?.leased || 0));
  $('tel-dbsize').textContent = fmtBytes(st.db_size_bytes || 0);
  $('sys-config-rev').textContent = `Revision ${st.config_revision}`;

  $('system-next').textContent = st.next_scan_at
    ? `Next scan · ${localTime(st.next_scan_at)}`
    : 'No upcoming scans';
  const health = [...(st.degraded_reasons || [])];
  if (st.active_embeddings && !st.ready_embeddings?.length)
    health.push('Keyword search is available while the embedding indexes are prepared.');
  $('system-health').innerHTML = health.length
    ? health.map((r) => `<p>${esc(r)}</p>`).join('')
    : '<p>The service is running.</p>';
}

function renderAuditTable(events) {
  const tb = $('audit-tbody');
  if (!events.length) {
    tb.innerHTML = '<tr><td colspan="5" class="muted-text">No audit events recorded.</td></tr>';
    return;
  }
  tb.innerHTML = events
    .map(
      (e) => `
      <tr>
        <td class="mono">${e.config_revision}</td>
        <td title="${esc(new Date(e.changed_at).toLocaleString())}">${localTime(e.changed_at)}</td>
        <td>${esc(titleCase(e.actor_id))}</td>
        <td>${esc(titleCase(e.action))}</td>
        <td class="mono">${esc(state.status?.roots?.find((r) => r.root_id === e.target_id)?.label || e.target_id || '—')}</td>
      </tr>`
    )
    .join('');
}

// --- Wire Up Events ---
function bindEvents() {
  document.querySelectorAll('.nav-item').forEach((btn) => {
    btn.addEventListener('click', () => switchView(btn.dataset.view));
  });
  ops.bind();
  window.addEventListener('hashchange', () => switchView(location.hash.slice(1)));
  $('btn-reconnect').onclick = refreshStatus;
  $('sign-out').onclick = async () => {
    $('sign-out').disabled = true;
    try {
      await api('/api/logout', { method: 'POST' });
      endSession(false);
    } catch (error) {
      if (!leaving) {
        $('sign-out').disabled = false;
        toast('Could not sign out. Check your connection and try again.', 'err');
      }
    }
  };
  window.addEventListener('pageshow', (e) => {
    if (e.persisted && state.remote) location.reload();
  });
  $('rail-status-pill').onclick = () => {
    const st = state.status;
    if (st?.queue.dead) ops.selectFilter('dead', '');
    else if (st?.active_scans || st?.queue.queued || st?.queue.leased) ops.selectFilter('active', '');
    switchView(
      st?.queue.dead || st?.indexing_paused || st?.active_scans || st?.queue.queued || st?.queue.leased
        ? 'activity'
        : 'system'
    );
  };
  $('filter-clear').onclick = () => {
    $('search-form').reset();
    document.querySelector('[data-mode=hybrid]').click();
  };
  $('search-input').addEventListener('keydown', (event) => {
    if (event.key === 'ArrowDown') {
      event.preventDefault();
      $('results-list').querySelector('.result-row')?.focus();
    }
  });
  $('search-input').addEventListener('search', () => {
    if (!$('search-input').value) runSearch();
  });
  document
    .querySelectorAll('dialog')
    .forEach((dialog) => dialog.addEventListener('close', () => dialog.querySelector('.modal-error')?.remove()));

  // Search form & controls
  $('search-form').addEventListener('submit', (e) => {
    e.preventDefault();
    runSearch(false);
  });
  document.querySelectorAll('#mode-segmented .seg-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.mode = btn.dataset.mode;
      document.querySelectorAll('#mode-segmented .seg-btn').forEach((b) => {
        b.classList.toggle('active', b === btn);
        b.setAttribute('aria-pressed', b === btn);
      });
      runSearch(false);
    });
  });
  ['filter-root', 'filter-family', 'filter-ext', 'filter-date'].forEach((id) => {
    $(id).addEventListener('change', () => runSearch(false));
  });
  $('btn-load-more').addEventListener('click', () => runSearch(true));

  // Add folder buttons
  $('btn-quick-add-folder').addEventListener('click', openAddFolderModal);
  $('btn-add-folder').addEventListener('click', openAddFolderModal);
  $('btn-browse-go').addEventListener('click', () => {
    browseHostFS($('folder-path-input').value.trim());
  });
  $('folder-path-input').addEventListener('input', () => {
    ++browseRequest;
    $('btn-confirm-add-folder').disabled = true;
    $('browser-list').textContent = 'Choose Go to check this path before adding it.';
  });
  $('folder-path-input').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      $('btn-browse-go').click();
    }
  });
  $('modal-add-folder').addEventListener('close', () => {
    ++browseRequest;
  });
  $('add-folder-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const add = $('btn-confirm-add-folder');
    if (add.disabled || $('folder-path-input').value !== state.browsePath) return;
    add.disabled = true;
    const request = browseRequest;
    try {
      await api('/api/folders', {
        method: 'POST',
        body: JSON.stringify({
          path: state.browsePath,
          config_revision: state.status?.config_revision,
          label: $('folder-label-input').value.trim(),
          allow_content: $('folder-allow-content').checked,
          names_only: $('folder-names-only').checked,
        }),
      });
      if (request === browseRequest) $('modal-add-folder').close();
      toast(
        state.status?.indexing_paused
          ? 'Folder added. Scanning will start on resume.'
          : 'Folder added. Scanning now.'
      );
      await refreshStatus();
      if (state.view === 'folders') loadFolders();
      if (state.view === 'search') runSearch(false);
    } catch (err) {
      if (request === browseRequest) add.disabled = false;
      if (err.status === 409) await refreshStatus();
      toast(err.message, 'err');
    }
  });

  // Close modal helpers
  document.querySelectorAll('[data-close-modal]').forEach((b) => {
    b.addEventListener('click', () => $(b.dataset.closeModal).close());
  });

  // Inspector drawer
  $('btn-close-drawer').addEventListener('click', closeInspector);
  $('drawer-backdrop').addEventListener('click', closeInspector);
  $('reader-controls').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && e.target.matches('input')) $('btn-reader-load')?.click();
  });
  const tabs = Array.from(document.querySelectorAll('.tab-btn'));
  tabs.forEach((b, i) => {
    b.addEventListener('keydown', (e) => {
      if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
      e.preventDefault();
      const next = tabs[(i + tabs.length + (e.key === 'ArrowRight' ? 1 : -1)) % tabs.length];
      next.focus();
      next.click();
    });
    b.addEventListener('click', () => {
      setDrawerTab(b.dataset.dtab);
      if (b.dataset.dtab === 'read' && !$('reader-controls').dataset.loaded) $('btn-reader-load')?.click();
      if (b.dataset.dtab === 'find') $('find-in-file-input').focus();
    });
  });

  $('btn-insp-enrich').addEventListener('click', async () => {
    if (!state.activeFile) return;
    const current = state.activeFile;
    const button = $('btn-insp-enrich');
    const text = button.textContent;
    button.disabled = true;
    button.textContent = 'Queueing…';
    try {
      await api(`/api/files/${encodeURIComponent(state.activeFile.file.file_id)}/enrich`, { method: 'POST' });
      toast('Preview queued. Track progress in Activity.');
      await refreshStatus();
    } catch (err) {
      toast(err.message, 'err');
    } finally {
      if (current === state.activeFile) {
        button.disabled = false;
        button.textContent = text;
      }
    }
  });

  $('btn-insp-copy-cite').addEventListener('click', async () => {
    if (!state.activeFile) return;
    const f = state.activeFile.file;
    const cite = `CyberData File Reference\n- file_id: ${f.file_id}\n- file_revision: ${f.file_revision}\n- path: ${f.root_label}/${f.relative_path}\n- coverage: ${state.activeFile.coverage_label}\n${state.activeFile.summary ? `- summary: ${state.activeFile.summary.content_summary}\n` : ''}`;
    await copyText(cite, 'Copied file citation');
  });

  $('btn-insp-reveal').addEventListener('click', async () => {
    if (!state.activeFile) return;
    try {
      await api(`/api/files/${encodeURIComponent(state.activeFile.file.file_id)}/reveal`, { method: 'POST' });
    } catch (err) {
      toast(err.message, 'err');
    }
  });

  $('find-in-file-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    if (!state.activeFile) return;
    const det = state.activeFile;
    const request = ++findRequest;
    const q = $('find-in-file-input').value.trim();
    const out = $('find-in-file-results');
    if (!q) return;
    out.innerHTML = '<p class="muted-text">Searching inside file…</p>';
    try {
      const res = await api(`/api/files/${encodeURIComponent(state.activeFile.file.file_id)}/find`, {
        method: 'POST',
        body: JSON.stringify({ query: q, max_hits: 15, file_revision: det.file.file_revision }),
      });
      if (det !== state.activeFile || request !== findRequest) return;
      if (!res.matches?.length) {
        out.innerHTML = `<p class="muted-text">${det.file.file_family === 'pdf' ? 'No matches in embedded text or indexed transcripts. Choose Read Source, then View page to check a scan.' : `No occurrences of "${esc(q)}" found in this file.`}</p>`;
        return;
      }
      out.innerHTML = res.matches
        .map(
          (m, idx) => `
          <button type="button" class="find-hit" data-hit-idx="${idx}">
            <span class="find-hit-loc mono">${esc(m.locator)}</span>
            <span class="find-hit-snip">${highlighted(m.snippet, q)}</span>
          </button>`
        )
        .join('');
      out.querySelectorAll('.find-hit').forEach((el) => {
        el.onclick = () => {
          const m = res.matches[Number(el.dataset.hitIdx)];
          setDrawerTab('read');
          const stInp = $('reader-start');
          const ctInp = $('reader-count');
          const shInp = $('reader-sheet');
          if (stInp) stInp.value = m.selector.start;
          if (ctInp) ctInp.value = m.selector.count;
          if (shInp && m.selector.sheet) shInp.value = m.selector.sheet;
          $('btn-reader-load')?.click();
          $('source-reader').focus({ preventScroll: true });
        };
      });
    } catch (err) {
      if (det === state.activeFile && request === findRequest)
        out.innerHTML = `<div class="banner banner-warn">${esc(err.message)}</div>`;
    }
  });

  // AI Connect tabs & copy
  document.querySelectorAll('#mcp-client-tabs .seg-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.activeMCPClient = btn.dataset.client;
      document.querySelectorAll('#mcp-client-tabs .seg-btn').forEach((b) => {
        b.classList.toggle('active', b === btn);
        b.setAttribute('aria-pressed', b === btn);
      });
      renderConnectView(true);
    });
  });
  $('btn-copy-mcp').addEventListener('click', async () => {
    await copyText($('mcp-snippet-code').textContent, 'Copied MCP configuration');
  });

  // Global keyboard shortcuts: '/' focuses search, 'Escape' closes drawer
  document.addEventListener('keydown', (e) => {
    if (document.querySelector('dialog[open]')) return;
    if (
      e.key === '/' &&
      !e.target.matches('input,textarea,select') &&
      $('inspector-drawer').classList.contains('hidden')
    ) {
      e.preventDefault();
      switchView('search');
      $('search-input').focus();
    } else if (e.key === 'Escape') {
      if (!$('inspector-drawer').classList.contains('hidden')) {
        closeInspector();
      }
    }
  });
}

async function boot() {
  bindEvents();
  try {
    await initSession();
  } catch {
    $('offline-banner').classList.remove('hidden');
  }
  if (leaving) return;
  await refreshStatus();
  if (leaving) return;
  switchView(location.hash.slice(1));
  if (state.view === 'search') runSearch();
  let timer,
    polling = false;
  const tick = async () => {
    if (polling) return;
    polling = true;
    if (!document.hidden) await refreshStatus();
    polling = false;
    timer = setTimeout(tick, state.view === 'activity' || state.status?.active_scans ? 2500 : 5000);
  };
  timer = setTimeout(tick, 2500);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) {
      clearTimeout(timer);
      tick();
    }
  });
}

boot();
