// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

// Local times are used for activity. Rule times always retain their own zone.
const $ = (id) => document.getElementById(id);
const dateTime = new Intl.DateTimeFormat(undefined, {
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
});
export const localTime = (ms) => (ms ? dateTime.format(ms) : '—');

const taskLabels = {
  refresh_file: 'Extract preview',
  embed_filename: 'Index filename',
  embed_summary: 'Index summary',
};
const jobLabels = {
  queued: 'Queued',
  leased: 'Running',
  dead: 'Failed',
  done: 'Completed',
  cancelled: 'Cancelled',
};
const reasonTitles = {
  extract_timeout: 'Preview timeout',
  extract_failed: 'Unreadable format',
  extract_crash: 'Reader stopped',
  pdf_unreadable: 'Unreadable PDF',
  pdf_vlm_unavailable: 'Vision model unavailable',
  pdf_vlm_permission: 'Preview access required',
  pdf_vlm_empty: 'No text returned',
  pdf_vlm_changed: 'Vision model changed',
  extract_budget: 'Preview limit',
  summary_transient: 'Summary unavailable',
  embed_transient: 'Embedding unavailable',
  provider_offline: 'Model offline',
  embed_rejected: 'Input rejected',
  dimension_mismatch: 'Embedding size changed',
  invalid_vector: 'Invalid embedding',
  model_timeout: 'Model timed out',
  model_busy: 'Vision queue full',
  model_network: 'Connection failed',
  model_rate_limit: 'Rate limit reached',
  model_server: 'Model server error',
  model_auth: 'Authentication failed',
  model_rejected: 'Request rejected',
  model_response: 'Invalid response',
  model_truncated: 'Output limit reached',
  model_policy: 'Destination blocked',
  model_unavailable: 'No available model',
  file_changed: 'File changed',
  open_failed: 'File unavailable',
  root_permission_denied: 'Folder permission required',
  mount_changed: 'Drive or mount changed',
  root_unreadable: 'Folder unavailable',
};
export const issueTitle = (code) => reasonTitles[code] || code.replaceAll('_', ' ');
const reasons = {
  pdf_vlm_unavailable: 'Check the active vision model in Models & System, then retry.',
  pdf_vlm_permission: 'Check the folder’s selected preview permission for the active vision model.',
  pdf_vlm_empty: 'The model found no readable text. Open the PDF and choose Read Source, then View page.',
  pdf_vlm_changed: 'Review the active model and folder permissions before requesting a new preview.',
  pdf_unreadable: 'Try another page or open the original in a PDF reader.',
  dimension_mismatch: 'Embedding size changed. Check the model profile.',
  extract_timeout: 'Preview took too long. Retry when the file is available locally.',
  extract_failed: 'Could not read this format. Check the source file before retrying.',
  extract_crash: 'The preview reader stopped unexpectedly. Check the file before retrying.',
  extract_budget: 'Preview reached the read limit. The filename remains searchable.',
  summary_transient: 'Summary request failed. Test the summarizer connection.',
  embed_transient: 'Embedding request failed. Test the embedding connection.',
  provider_offline: 'Model unavailable. Check the connection.',
  embed_rejected: 'Embedding model rejected this input.',
  invalid_vector: 'Model returned an invalid embedding.',
  model_timeout: 'Check server load. If this persists, lower concurrency or increase the relevant timeout under Limits.',
  model_busy: 'Timed out waiting for other images to finish. Retry later or review the simultaneous image limit for this endpoint.',
  model_network: 'Check that the server is reachable from the computer running CyberData and that local network access is allowed.',
  model_rate_limit: 'Wait before retrying. For images, try fewer simultaneous requests under Limits.',
  model_server: 'The provider could not complete the request. Test the model after the service recovers.',
  model_auth: 'Check the API key or environment variable and model access. Restart CyberData after changing the service environment.',
  model_rejected: 'Check the model ID, API format and supported inputs. Retry after correcting the request.',
  model_response: 'The reply was empty or had an unexpected format. Test the model and check its compatibility with this task.',
  model_truncated: 'Increase the output tokens for this task under Limits, then retry.',
  model_policy: 'PDF page analysis needs a vision model on the local computer or a private network.',
  model_unavailable: 'Test the primary and fallbacks in Models & System. Check folder access for each destination.',
  root_permission_denied: 'System privacy permissions blocked access to this folder. Allow CyberData in Privacy & Security → Files and Folders, then click Retry access in Folders.',
  root_unreadable: 'Folder unavailable. Check access or reconnect the drive.',
  mount_changed: 'Drive or cloud storage mount changed. Choose Reconnect folder in Folders to resume without rebuilding your index.',
  file_changed: 'File changed during indexing. Scan the folder again.',
  open_failed: 'Cannot open the file. Check access before retrying.',
  daemon_restarted: 'Service restarted during this scan.',
  walk_interrupted: 'The scan ended early.',
  stopped: 'Stopped by user',
  paused: 'Indexing paused',
};
export function explain(code) {
  if (!code) return '';
  if (code.startsWith('walk_errors:'))
    return `${code.split(':')[1]} entries could not be checked. Existing records retained.`;
  return reasons[code] || code.replaceAll('_', ' ');
}
const weekdays = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
function repeatText(days) {
  const key = days.join('');
  return (
    { '0123456': 'Every day', 12345: 'Weekdays', '06': 'Weekends' }[key] ||
    days.map((day) => weekdays[day]).join(', ')
  );
}

// Polling must not steal focus or close a menu while the operator is using it.
function render(element, html) {
  if (element.dataset.rendered === html) return;
  const focusKey = element.contains(document.activeElement) && document.activeElement.dataset.focus;
  const expanded = [...element.querySelectorAll('details[open]')].map((d) => d.dataset.issue);
  element.innerHTML = html;
  element.dataset.rendered = html;
  for (const key of expanded) {
    const d = element.querySelector(`details[data-issue="${CSS.escape(key)}"]`);
    if (d) d.open = true;
  }
  if (focusKey) {
    element.querySelector(`[data-focus="${CSS.escape(focusKey)}"]`)?.focus({ preventScroll: true });
  }
}

export function operations({
  state,
  api,
  toast,
  esc,
  refreshStatus,
  switchView,
  openInspector,
  openAddFolderModal,
}) {
  let filter = '',
    offset = 0,
    activityID = 0,
    scheduleID = 0;
  let schedules = [],
    editing = '';
  const pageSize = 25;
  const paused = () => !!state.status?.indexing_paused;
  const rootOptions = () =>
    '<option value="">All folders</option>' +
    (state.status?.roots || []).map((r) => `<option value="${esc(r.root_id)}">${esc(r.label)}</option>`).join('');

  async function act(button, request) {
    if (button.disabled) return;
    button.disabled = true;
    try {
      await request();
    } catch (e) {
      toast(e.message, 'err');
    } finally {
      button.disabled = false;
      await refreshStatus();
    }
  }
  const post = (path, body = {}) => api(path, { method: 'POST', body: JSON.stringify(body) });

  let scope = '';
  function selectFilter(name, rootID = scope) {
    if (scope !== rootID || filter !== name) $('activity-error-filter').value = '';
    $('btn-retry-dead').classList.add('hidden');
    scope = rootID;
    filter = name;
    offset = 0;
    loadActivity();
  }

  function update(st) {
    const q = st.queue;
    const count = $('nav-activity-count');
    count.textContent = q.dead || q.leased + q.queued + (st.active_scans || 0);
    count.classList.toggle('hidden', count.textContent === '0');
    count.classList.toggle('has-issues', q.dead > 0);
    count.title = q.dead ? 'Failed jobs' : 'Active work';
    $('paused-banner').classList.toggle('hidden', !st.indexing_paused);
    $('paused-message').textContent =
      (st.resume_at ? `Paused until ${localTime(st.resume_at)}.` : 'Indexing paused.') +
      (q.leased ? ' Finishing work already in progress.' : ' Search remains available.');
    $('pause-controls').classList.toggle('hidden', st.indexing_paused);
    $('btn-scan-all').disabled = paused() || !st.roots?.length || !!st.active_scans;
    if (state.view === 'activity') loadActivity();
    if (state.view === 'schedules') loadSchedules();
  }

  function scanRow(s) {
    const running = s.status === 'running';
    const status = {
      running: 'Scanning',
      complete: 'Complete',
      partial: 'Partial',
      interrupted: 'Interrupted',
      failed: 'Failed',
    }[s.status];
    const elapsed = Math.max(0, Math.round(((s.finished_at || Date.now()) - s.started_at) / 1000));
    const length = elapsed >= 60 ? `${Math.floor(elapsed / 60)}m ${elapsed % 60}s` : `${elapsed}s`;
    return `<div class="operation-row">
      <div class="operation-title">
        <strong>${esc(s.label)}</strong>
        <small>${esc(s.trigger_kind.charAt(0).toUpperCase() + s.trigger_kind.slice(1))} · ${localTime(s.started_at)} · ${elapsed ? length : '&lt;1s'}</small>
      </div>
      <div class="operation-detail">
        <strong class="${running ? 'accent-text' : s.status === 'complete' ? '' : 'warn-text'}">${status}</strong>
        <small>${s.files_seen} seen · ${s.files_changed} changed · ${s.files_deleted} removed from index</small>
        ${s.error_code ? `<small class="warn-text">${esc(explain(s.error_code))}</small>` : ''}
      </div>
      <div class="row-actions">
        <button class="btn btn-secondary btn-sm" data-focus="scan-${s.scan_id}" data-scan="${esc(s.root_id)}" data-action="${running ? 'stop' : 'scan'}" ${!running && paused() ? 'disabled' : ''}>
          ${running ? 'Stop scan' : 'Scan again'}
        </button>
      </div>
    </div>`;
  }

  function jobRow(j) {
    const delayed = j.state === 'queued' && j.run_after > Date.now();
    const retry = j.state === 'dead' || j.state === 'cancelled' || delayed;
    const label =
      {
        paused: 'Paused',
        offline: 'Folder offline',
        unknown: 'Checking folder access',
        retry: 'Waiting to retry',
      }[j.blocked_reason] || jobLabels[j.state];
    const time = delayed ? `Next attempt · ${localTime(j.run_after)}` : localTime(j.updated_at);
    const issue = j.state !== 'leased' && j.error_code;
    const slash = j.relative_path.lastIndexOf('/');
    const folder = slash < 0 ? j.label : j.label + ' / ' + j.relative_path.slice(0, slash);
    const jobName = j.relative_path.slice(slash + 1);
    const more = issue
      ? `<details class="job-cause" data-issue="${j.job_id}">
      <summary data-focus="reason-${j.job_id}">${esc(issueTitle(j.error_code))}</summary>
      <small>${esc(explain(j.error_code))}</small>
      ${issue.startsWith('model_') ? `<small>Job ${esc(j.job_id)} · <button type="button" class="text-btn" data-go="system">Review models</button></small>` : ''}
    </details>`
      : '';
    return `<div class="operation-row job-row">
      <div class="operation-title">
        <button class="file-link" title="${esc(j.relative_path)}" data-focus="file-${j.job_id}" data-inspect="${esc(j.file_id)}">${esc(jobName)}</button>
        <small class="job-path mono" title="${esc(folder)}">${esc(folder)}</small>
      </div>
      <div class="operation-detail">
        <span>${taskLabels[j.kind]}</span>
        <small>${j.attempts} attempt${j.attempts === 1 ? '' : 's'}</small>
      </div>
      <div class="operation-detail">
        ${j.state !== 'dead' || !issue ? `<strong class="${j.state === 'leased' ? 'accent-text' : ''}">${label}</strong>` : ''}
        ${more}
        <small>${time}</small>
      </div>
      <div class="row-actions">
        ${retry ? `<button class="btn btn-secondary btn-sm" data-focus="retry-${j.job_id}" data-job="${j.job_id}" data-action="retry">${j.state === 'cancelled' ? 'Requeue' : delayed ? 'Retry now' : 'Retry'}</button>` : ''}
        ${j.state === 'queued' ? `<button class="btn btn-secondary btn-sm" data-focus="cancel-${j.job_id}" data-job="${j.job_id}" data-action="cancel">Cancel</button>` : ''}
      </div>
    </div>`;
  }

  let checkingCoverage = false,
    skipsOffset = 0,
    skipsRequest = 0,
    coverageRetry = 0,
    skipVersion;
  const skipReasons = {
    encrypted: 'Encrypted',
    unsupported: 'Unsupported format',
    malformed: 'Invalid file structure',
    too_large: 'Read limit reached',
    no_text: 'No readable text',
  };

  async function loadCoverage() {
    if (checkingCoverage || Date.now() < coverageRetry) return;
    checkingCoverage = true;
    const section = $('processing');
    const skips = $('processing-skips');
    try {
      const stats = await api('/api/processing');
      if (!Number.isSafeInteger(stats.total) || (!stats.total && !stats.excluded)) {
        section.classList.add('hidden');
        skips.open = false;
        return;
      }
      section.classList.remove('hidden');
      const scopeLabel = `All folders · ${stats.total.toLocaleString()} eligible`;
      $('processing-scope').textContent =
        scopeLabel + (stats.excluded ? ` · ${stats.excluded.toLocaleString()} names only` : '');
      const labels = [
        ['ready', 'Ready'],
        ['metadata', 'Metadata only'],
        ['pending', 'Pending'],
        ['failed', 'Failed'],
        ['encrypted', 'Encrypted'],
        ['unsupported', 'Unsupported'],
      ];
      render(
        $('processing-counts'),
        labels
          .map(
            ([key, label]) =>
              `<span><strong class="${stats[key] && key === 'failed' ? 'warn-text' : ''}">${Number(stats[key] || 0).toLocaleString()}</strong> ${label}</span>`
          )
          .join('')
      );
      const skipped = stats.encrypted + stats.unsupported;
      skips.classList.toggle('hidden', !skipped);
      if (!skipped) skips.open = false;
      const summary = `Review ${skipped.toLocaleString()} skipped file${skipped === 1 ? '' : 's'}`;
      const version = [stats.encrypted, stats.unsupported, state.status?.config_revision].join('/');
      if (skipVersion !== version) {
        skipVersion = version;
        $('skips-summary').textContent = summary;
        if (skips.open) loadSkips(skipsOffset);
      }
    } catch (error) {
      // Older services don't have processing coverage. Job history still works.
      if (error.status === 404) coverageRetry = Date.now() + 60_000;
      section.classList.add('hidden');
      skips.open = false;
    } finally {
      checkingCoverage = false;
    }
  }

  async function loadSkips(start) {
    const id = ++skipsRequest;
    const list = $('skips-list');
    const pager = $('skips-pager');
    const params = new URLSearchParams({ offset: start, limit: pageSize });
    list.setAttribute('aria-busy', 'true');
    if (!list.childElementCount) render(list, '<p class="muted-text">Loading skipped files…</p>');
    $('skips-prev').disabled = $('skips-next').disabled = true;
    try {
      const data = await api('/api/processing/skips?' + params);
      if (id !== skipsRequest) return;
      if (start && start >= data.total) return loadSkips(0);
      const entries = (data.items || []).slice(0, pageSize);
      skipsOffset = start;
      const rows = entries.map((entry) => {
        const i = entry.relative_path.lastIndexOf('/');
        const folder = entry.label + (i < 0 ? '' : ' / ' + entry.relative_path.slice(0, i));
        return `<div class="skip-row">
          <div class="operation-title">
            <button type="button" class="file-link" data-focus="skip-${esc(entry.file_id)}" data-inspect="${esc(entry.file_id)}" title="${esc(entry.relative_path)}">${esc(entry.relative_path.slice(i + 1))}</button>
            <small class="mono">${esc(folder)}</small>
          </div>
          <span>${esc(skipReasons[entry.reason] || 'Preview unavailable')}</span>
        </div>`;
      });
      render(list, rows.join('') || '<p class="muted-text">No skipped files remain.</p>');
      list.scrollTop = 0;
      pager.classList.toggle('hidden', data.total <= pageSize);
      $('skips-prev').disabled = !start;
      $('skips-next').disabled = start + pageSize >= data.total;
      $('skips-range').textContent = `${start + 1}–${start + entries.length} of ${data.total.toLocaleString()}`;
    } catch {
      if (id !== skipsRequest) return;
      pager.classList.add('hidden');
      render(
        list,
        '<p role="alert">Could not load skipped files. <button class="text-btn" type="button">Try again</button></p>'
      );
      list.querySelector('button').onclick = () => loadSkips(start);
    } finally {
      if (id === skipsRequest) list.removeAttribute('aria-busy');
    }
  }

  async function loadActivity() {
    const st = state.status;
    if (!st || state.view !== 'activity') return;
    const request = ++activityID;
    loadCoverage();
    const q = st.queue;
    if (!filter) filter = q.dead && !q.queued && !q.leased ? 'dead' : 'active';
    const scans = filter === 'scans';
    const selector = $('activity-root');
    render(selector, rootOptions());
    selector.value = scope;
    if (selector.selectedIndex < 0) selector.value = scope = '';
    const root = scope;
    const errors = $('activity-error-filter');
    const reason = filter === 'dead' ? errors.value : '';

    const counts = { active: q.queued + q.leased, dead: q.dead, done: q.done };
    for (const btn of $('activity-filters').children) {
      const key = btn.dataset.jobs;
      btn.setAttribute('aria-pressed', key === filter);
      if (btn.firstElementChild) btn.firstElementChild.textContent = root ? '' : counts[key].toLocaleString();
    }
    const age = Math.floor(q.oldest_age_ms / 60000);
    const oldest = age ? (age >= 60 ? Math.floor(age / 60) + 'h ' + (age % 60) + 'm' : age + 'm') : 'under 1m';
    $('activity-summary').textContent =
      `${q.leased} running · ${q.queued} queued · ${st.total_files.toLocaleString()} file${st.total_files === 1 ? '' : 's'} indexed` +
      (q.queued ? ' · Oldest active job ' + oldest : '') +
      (st.next_scan_at && !paused() ? ` · Next scan ${localTime(st.next_scan_at)}` : '');
    const unavailable = (st.roots || []).filter((r) => r.health === 'offline' || r.health === 'degraded');
    const alert = $('activity-alert');
    const issues = [];
    if (unavailable.length)
      issues.push(
        `<span>Check access to ${unavailable.map((r) => esc(r.label)).join(', ')}. <button class="text-btn" data-go="folders">View folders</button></span>`
      );
    if (q.dead && filter !== 'dead')
      issues.push(
        `<button class="text-btn" data-show-failures>Review ${q.dead} failed job${q.dead === 1 ? '' : 's'}</button>`
      );
    render(alert, issues.join(''));
    alert.classList.toggle('hidden', !issues.length);
    const params = new URLSearchParams({
      state: scans ? 'active' : filter,
      root_id: root,
      error_code: reason,
      limit: pageSize,
      offset,
    });
    try {
      const data = await api('/api/activity?' + params);
      if (request !== activityID || state.view !== 'activity') return;
      if (offset && offset >= data.total) {
        offset = Math.max(0, Math.floor((data.total - 1) / pageSize) * pageSize);
        return loadActivity();
      }
      $('activity-error').classList.add('hidden');
      const items = scans ? data.scans : data.jobs;
      render(
        $('running-scans'),
        scans
          ? ''
          : data.scans
              .filter((s) => s.status === 'running')
              .map(scanRow)
              .join('')
      );
      $('activity-heading').textContent = scans
        ? 'Recent folder scans'
        : {
            active: 'Indexing jobs',
            dead: 'Failed jobs',
            done: 'Completed jobs',
            cancelled: 'Cancelled jobs',
          }[filter] + (root ? ' · ' + data.total.toLocaleString() : '');
      const codes = Object.entries(data.failures || {});
      const reasonsHTML =
        '<option value="">All errors</option>' +
        codes.map(([code, n]) => `<option value="${esc(code)}">${esc(issueTitle(code))} (${n})</option>`).join('');
      render(errors, reasonsHTML);
      if (reason && !data.failures?.[reason]) {
        errors.value = '';
        return selectFilter('dead');
      }
      errors.value = reason;
      errors.classList.toggle('hidden', filter !== 'dead' || (!reason && codes.length < 2));
      const retryButton = $('btn-retry-dead');
      retryButton.classList.toggle('hidden', filter !== 'dead' || !data.total);
      retryButton.textContent = root || reason ? `Retry ${data.total} matching` : 'Retry all failed jobs';
      retryButton.disabled = !data.total;
      retryButton.dataset.query = new URLSearchParams({ root_id: root, error_code: reason });
      let html = items.map(scans ? scanRow : jobRow).join('');
      if (!scans && items.length) {
        html =
          `<div class="job-columns" aria-hidden="true"><span>File</span><span>Task</span><span>${filter === 'dead' ? 'Reason' : 'Status'}</span><span></span></div>` +
          html;
      }
      if (!html) {
        const message = {
          dead: 'No failed jobs',
          active: paused() ? 'No jobs waiting' : 'No pending jobs',
          done: 'No completed jobs yet',
          cancelled: 'No cancelled jobs',
          scans: 'No scans yet',
        }[filter];
        const hint = !st.roots?.length
          ? '<button class="text-btn" data-add-folder>Add your first folder</button>'
          : filter === 'active'
            ? '<button class="text-btn" data-scan-history>View scan history</button>'
            : filter === 'cancelled'
              ? 'Queued jobs you cancel can be restored here.'
              : '';
        html = `<div class="empty-state"><h2>${message}</h2>${hint}</div>`;
      }
      render($('activity-list'), html);
      $('activity-pager').classList.toggle('hidden', scans || data.total <= pageSize);
      $('jobs-prev').disabled = offset === 0;
      $('jobs-next').disabled = offset + pageSize >= data.total;
      $('jobs-range').textContent = `${offset + 1}–${offset + items.length} of ${data.total}`;
    } catch (e) {
      if (request !== activityID) return;
      $('btn-retry-dead').classList.add('hidden');
      $('activity-error').textContent = e.message;
      $('activity-error').classList.remove('hidden');
    }
  }

  function scheduleRow(rule) {
    const label = rule.root_id
      ? state.status.roots?.find((r) => r.root_id === rule.root_id)?.label || 'Folder unavailable'
      : 'All folders';
    const when = rule.enabled
      ? rule.next_run_at <= Date.now()
        ? paused()
          ? 'On resume'
          : 'Due now'
        : localTime(rule.next_run_at)
      : 'Disabled';
    const button = (action, text, disabled = false) =>
      `<button class="btn btn-secondary btn-sm" aria-label="${text} · ${esc(rule.name)}" data-focus="${action}-${esc(rule.id)}" data-rule="${action}" ${disabled ? 'disabled' : ''}>${text}</button>`;
    return `<div class="schedule-row" data-schedule="${esc(rule.id)}">
      <div class="operation-title">
        <strong>${esc(rule.name)}</strong><small>${esc(label)}</small>
      </div>
      <div class="operation-detail">
        <strong>${esc(repeatText(rule.days))} · <span class="mono">${esc(rule.time)}</span></strong>
        <small>${esc(rule.timezone)}</small>
      </div>
      <div class="operation-detail">
        <strong class="${rule.enabled ? 'accent-text' : 'muted-text'}">${when}</strong>
        <small>${rule.last_run_at ? 'Last scheduled ' + localTime(rule.last_run_at) : 'No runs yet'}</small>
      </div>
      <div class="row-actions">
        <input class="switch" type="checkbox" role="switch" aria-label="Enable ${esc(rule.name)}" data-rule="toggle" data-focus="toggle-${esc(rule.id)}" ${rule.enabled ? 'checked' : ''}>
        ${button('run', 'Run now', paused() || !state.status.roots?.length)}
        ${button('edit', 'Edit')}
        <button class="icon-btn" data-rule="remove" title="Delete schedule" aria-label="Delete ${esc(rule.name)}" data-focus="remove-${esc(rule.id)}">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true"><path d="M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7"/></svg>
        </button>
      </div>
    </div>`;
  }

  async function loadSchedules() {
    if (state.view !== 'schedules' || !state.status) return;
    const request = ++scheduleID;
    try {
      const res = await api('/api/schedules');
      if (request !== scheduleID) return;
      schedules = res.schedules;
      $('schedule-error').classList.add('hidden');
      const active = schedules.filter((s) => s.enabled).length;
      const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
      $('schedule-summary').textContent = `${active} of ${schedules.length} enabled · Next runs shown in ${zone}`;
      let html =
        schedules.map(scheduleRow).join('') ||
        '<div class="empty-state"><h2>No scheduled scans</h2><p>Create a schedule to check some or all folders automatically.</p></div>';
      if (schedules.length)
        html =
          '<div class="schedule-columns" aria-hidden="true"><span>Schedule</span><span>Repeat</span><span>Next run</span><span></span></div>' +
          html;
      if (!state.status.roots?.length)
        html +=
          '<p class="notice">Schedules need a watched folder. <button class="text-btn" data-add-folder>Add folder</button></p>';
      render($('schedules-list'), html);
    } catch (e) {
      if (request !== scheduleID) return;
      $('schedule-error').textContent = e.message;
      $('schedule-error').classList.remove('hidden');
    }
  }

  function chooseDays(days) {
    for (const box of $('sched-days').querySelectorAll('input')) box.checked = days.includes(box.value);
    for (const btn of document.querySelectorAll('[data-days]'))
      btn.setAttribute('aria-pressed', btn.dataset.days === days);
  }

  function editSchedule(rule) {
    editing = rule?.id || '';
    $('schedule-title').textContent = rule ? 'Edit schedule' : 'New schedule';
    $('sched-name').value = rule?.name || '';
    $('sched-root').innerHTML = rootOptions();
    $('sched-root').value = rule?.root_id || '';
    $('sched-time').value = rule?.time || '03:00';
    $('sched-tz').value =
      rule?.timezone || state.status?.scan_timezone || Intl.DateTimeFormat().resolvedOptions().timeZone;
    $('sched-enabled').checked = rule?.enabled ?? true;
    chooseDays(rule?.days.join('') || '0123456');
    $('sched-validation').classList.add('hidden');
    $('modal-schedule').showModal();
  }

  function saveSchedule(id, rule) {
    return api('/api/schedules' + (id ? '/' + encodeURIComponent(id) : ''), {
      method: id ? 'PUT' : 'POST',
      body: JSON.stringify(rule),
    });
  }

  function bind() {
    $('sched-days').innerHTML = weekdays
      .map((day, i) => `<label><input type="checkbox" name="day" value="${i}"><span>${day}</span></label>`)
      .join('');
    $('time-zones').innerHTML = ['UTC', ...(Intl.supportedValuesOf?.('timeZone') || [])]
      .map((z) => `<option value="${esc(z)}"></option>`)
      .join('');
    $('btn-add-schedule').onclick = () => editSchedule();
    $('sched-days').onchange = () => chooseDays(new FormData($('schedule-form')).getAll('day').join(''));
    document.querySelectorAll('[data-days]').forEach((b) => (b.onclick = () => chooseDays(b.dataset.days)));
    $('schedule-form').onsubmit = async (event) => {
      event.preventDefault();
      const btn = event.currentTarget.querySelector('[type=submit]');
      const days = new FormData(event.currentTarget).getAll('day').map(Number);
      if (btn.disabled) return;
      btn.disabled = true;
      btn.textContent = 'Saving…';
      try {
        if (!days.length) throw new Error('Select at least one day.');
        await saveSchedule(editing, {
          name: $('sched-name').value.trim(),
          root_id: $('sched-root').value,
          time: $('sched-time').value,
          timezone: $('sched-tz').value.trim(),
          enabled: $('sched-enabled').checked,
          days,
        });
        $('modal-schedule').close();
        toast(editing ? 'Schedule updated' : 'Schedule created');
        await refreshStatus();
      } catch (e) {
        $('sched-validation').textContent = e.message;
        $('sched-validation').classList.remove('hidden');
      } finally {
        btn.disabled = false;
        btn.textContent = 'Save schedule';
      }
    };
    $('schedules-list').onclick = (event) => {
      const btn = event.target.closest('[data-rule]');
      if (!btn) return;
      const rule = schedules.find((r) => r.id === btn.closest('[data-schedule]').dataset.schedule);
      const path = '/api/schedules/' + encodeURIComponent(rule.id);
      switch (btn.dataset.rule) {
        case 'edit':
          return editSchedule(rule);
        case 'toggle':
          return act(btn, async () => {
            try {
              await saveSchedule(rule.id, { ...rule, enabled: btn.checked });
              toast(btn.checked ? 'Schedule enabled' : 'Schedule disabled');
            } catch (e) {
              btn.checked = rule.enabled;
              throw e;
            }
          });
        case 'remove':
          if (!confirm(`Delete “${rule.name}”? This removes only the schedule. Your files and index stay intact.`))
            return;
          return act(btn, async () => {
            await api(path, { method: 'DELETE' });
            toast('Schedule removed');
          });
        case 'run':
          return act(btn, async () => {
            await post(path + '/run');
            toast('Scan requested');
            selectFilter('scans', rule.root_id || '');
            switchView('activity');
          });
      }
    };

    const skips = $('processing-skips');
    skips.ontoggle = () => {
      if (skips.open) return loadSkips(0);
      skipsRequest++;
      render($('skips-list'), '');
      $('skips-pager').classList.add('hidden');
    };
    for (const [button, step] of [
      ['skips-prev', -1],
      ['skips-next', 1],
    ]) {
      $(button).onclick = async () => {
        await loadSkips(Math.max(0, skipsOffset + pageSize * step));
        $('skips-summary').focus();
        $('skips-summary').scrollIntoView({ block: 'start' });
      };
    }
    $('activity-root').onchange = (e) => selectFilter(filter, e.target.value);
    $('activity-error-filter').onchange = () => selectFilter('dead');
    $('activity-filters').onclick = (e) => {
      const btn = e.target.closest('[data-jobs]');
      if (btn) selectFilter(btn.dataset.jobs);
    };
    $('jobs-prev').onclick = () => {
      if (!offset) return;
      offset -= pageSize;
      loadActivity();
      window.scrollTo(0, 0);
    };
    $('jobs-next').onclick = () => {
      offset += pageSize;
      loadActivity();
      window.scrollTo(0, 0);
    };
    $('view-activity').addEventListener('click', (e) => {
      const btn = e.target.closest('button');
      if (!btn) return;
      if (btn.hasAttribute('data-show-failures')) {
        selectFilter('dead', '');
      }
      if (btn.hasAttribute('data-scan-history')) selectFilter('scans');
      if (btn.dataset.inspect) openInspector(btn.dataset.inspect);
      if (btn.dataset.job)
        act(btn, async () => {
          await post(`/api/indexing/jobs/${btn.dataset.job}/${btn.dataset.action}`);
          toast(
            btn.dataset.action === 'cancel'
              ? 'Cancelled. Restore this job under Cancelled.'
              : paused()
                ? 'Queued for resume'
                : 'Job requeued'
          );
        });
      if (btn.dataset.scan)
        act(btn, async () => {
          await post(`/api/folders/${encodeURIComponent(btn.dataset.scan)}/${btn.dataset.action}`);
          toast(btn.dataset.action === 'stop' ? 'Stopping scan' : 'Scan requested');
        });
    });
    $('btn-scan-all').onclick = (e) =>
      act(e.currentTarget, async () => {
        await post('/api/indexing/scan');
        selectFilter('scans', '');
        toast('Scanning all folders');
      });
    $('btn-retry-dead').onclick = (e) =>
      act(e.currentTarget, async () => {
        const res = await post('/api/indexing/retry-dead?' + $('btn-retry-dead').dataset.query);
        toast(`${res.requeued} requeued${paused() ? ' for resume' : ''}`);
        selectFilter('active');
      });
    const pause = (button, paused, minutes = 0) =>
      act(button, async () => {
        await post('/api/indexing/pause', { paused, minutes });
        toast(paused ? 'Indexing paused' : 'Resuming indexing');
      });
    $('btn-toggle-pause').onclick = (e) => pause(e.currentTarget, true);
    $('btn-resume').onclick = (e) => pause(e.currentTarget, false);
    const menu = $('pause-menu');
    menu.ontoggle = () => {
      if (!menu.matches(':popover-open')) return;
      const rect = $('pause-controls').getBoundingClientRect();
      menu.style.left = Math.min(rect.left, window.innerWidth - menu.offsetWidth - 12) + 'px';
      menu.style.top = Math.max(6, Math.min(rect.bottom + 6, window.innerHeight - menu.offsetHeight - 6)) + 'px';
    };
    for (const b of menu.children)
      b.onclick = () => {
        menu.hidePopover();
        pause(b, true, Number(b.dataset.minutes));
      };
    document.addEventListener('click', (e) => {
      const btn = e.target.closest('button');
      if (btn?.dataset.go) switchView(btn.dataset.go);
      if (btn?.hasAttribute('data-add-folder')) openAddFolderModal();
    });
  }
  return { bind, update, loadActivity, loadSchedules, selectFilter };
}
