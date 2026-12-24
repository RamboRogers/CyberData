// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import { limitFields } from './model-limits.js';
import { explain, issueTitle } from './operations.js';

const $ = (id) => document.getElementById(id);
const roles = {
  summarizer: {
    title: 'Summarizer',
    intro: 'Create summaries from permitted previews. Add image support to read scans.',
    fallback: 'CyberData tries allowed models in order. Only models with image support receive images.',
    disabled: 'New summaries and vision analysis will stop.',
  },
  embeddings: {
    title: 'Embeddings',
    intro: 'Search by meaning across filenames and permitted summaries.',
    fallback: 'Each fallback builds its own index, even while the primary works. Searches try ready indexes in order.',
    disabled: 'Search will use keywords only.',
  },
};
const paths = { openai_chat: '/v1/chat/completions', openai_embeddings: '/v1/embeddings', nemotron_v2: '/v2/embed' };

export function activeModels(status) {
  return status?.model_routes ?? [status?.active_summarizer, status?.active_embeddings].filter(Boolean);
}

export function routeLabel(status, model) {
  const index = activeModels(status).filter((p) => p.role === model.role).findIndex((p) => p.profile_rowid === model.profile_rowid);
  return `${roles[model.role].title} · ${index === 0 ? 'Primary' : 'Fallback ' + index} · ${model.profile_id}`;
}

function route(config, role) {
  const primary = config[`active_${role}_rowid`];
  return primary ? [primary, ...(config[role + '_fallbacks'] || [])] : [];
}

function troubleshooting(message) {
  if (/HTTP (401|403)/.test(message)) return message + '. Check the API key or environment variable. Restart CyberData after changing the service environment.';
  if (/HTTP 404/.test(message)) return message + '. Check the API format, server URL and model ID.';
  if (/refused|no such host|timeout|deadline exceeded/i.test(message))
    return message + '. Check that the server is running and reachable from CyberData.';
  return message;
}

function testMessage(result) {
  if (!result.ok) return troubleshooting(result.detail);
  const detail = result.dimensions ? result.dimensions + ' dimensions' : result.detail;
  return `Connected · ${result.latency_ms} ms${detail ? ' · ' + detail : ''}`;
}

const stageLabels = {
  summary: 'File summary',
  image: 'Image summary',
  pdf: 'PDF indexing',
  interactive: 'Analyze page',
  curator: 'Folder recommendations',
  test: 'Connection test',
};

function requestHistory(esc) {
  const count = $('model-request-count');
  const errorsOnly = $('model-errors-only');
  const table = $('model-requests');
  let requests = [];
  let profiles = new Map();
  let previous;

  function render() {
    const failed = requests.filter((r) => r.error_code);
    count.textContent = requests.length
      ? `${requests.length} request${requests.length === 1 ? '' : 's'} · ${failed.length} failed`
      : 'No requests yet';
    count.classList.toggle('warn-text', !!failed.length);
    const rows = errorsOnly.checked ? failed : requests;
    const html = rows.map((r) => {
      const p = profiles.get(r.profile_rowid);
      const name = p?.profile_id || r.model_id;
      const time = new Date(r.at);
      const task = [stageLabels[r.stage] || r.stage, r.page && 'Page ' + r.page].filter(Boolean);
      const job = [r.job_id && 'Job ' + r.job_id, r.attempt && 'Attempt ' + r.attempt].filter(Boolean);
      const response = [r.http_status && 'HTTP ' + r.http_status, r.finish_reason, r.corrected && 'Adjusted image'].filter(Boolean);
      return `<tr>
        <td>${esc(time.toLocaleTimeString())}<small>${esc(time.toLocaleDateString())}</small></td>
        <td>${esc(name)}${name !== r.model_id ? `<small>${esc(r.model_id)}</small>` : ''}</td>
        <td>${esc(task.join(' · '))}<small>${esc(job.join(' · '))}</small></td>
        <td>${r.error_code ? `<strong class="warn-text">${esc(issueTitle(r.error_code))}</strong>` : 'Success'}
          <small>${esc(response.join(' · '))}</small>
          ${r.error_code ? `<small>${esc(explain(r.error_code))}</small>` : ''}</td>
        <td>${r.latency_ms >= 1000 ? (r.latency_ms / 1000).toFixed(1) + ' s' : esc(r.latency_ms ?? 0) + ' ms'}</td>
        <td>${esc(r.prompt_tokens ?? '—')} / ${esc(r.completion_tokens ?? '—')}</td>
      </tr>`;
    }).join('') || `<tr><td colspan="6" class="muted-text">${errorsOnly.checked ? 'No recent errors.' : 'Test a model or start indexing to see request details.'}</td></tr>`;
    if (previous !== html) {
      table.innerHTML = html;
      previous = html;
    }
  }

  errorsOnly.onchange = render;
  return (recent, saved) => {
    if (saved) profiles = new Map(saved.map((p) => [p.profile_rowid, p]));
    requests = recent || [];
    render();
  };
}

export function modelManager({ api, esc, toast, refreshStatus, loadSystemView }) {
  const list = $('models-list');
  const dialog = $('modal-add-model');
  const form = $('add-model-form');
  const placement = $('model-placement');
  const role = $('model-role');
  const adapter = $('model-adapter');
  const endpoint = $('model-endpoint');
  const keySource = $('model-key-source');
  const savedKey = keySource.querySelector('[value=saved]');
  const key = $('model-key');
  const keyEnv = $('model-key-env');
  const modelID = $('model-id');
  const choices = $('model-choices');
  const discover = $('model-discover');
  const status = $('model-discovery');
  const probe = $('model-probe');
  const test = $('model-test');
  const save = $('model-save');
  const action = $('modal-model-action');
  const confirm = $('model-action-confirm');
  const history = requestHistory(esc);
  const advanced = $('model-advanced');
  const limits = limitFields($('model-draft-limits'), $('model-limits-note'));
  const editLimits = limitFields($('model-edit-limits'));
  const limitsDialog = $('modal-model-limits');
  const limitsForm = $('model-limits-form');
  const limitsSave = $('save-model-limits');
  const tested = new Set();
  let config, draft, pendingRequest;
  let testPassed = false, copiedProfile;

  function health(snapshots, ready, recent, profiles) {
    history(recent, profiles);
    list.querySelectorAll('[data-index]').forEach((field) => {
      const available = ready?.includes(Number(field.dataset.index));
      field.textContent = available ? 'Index ready' : 'Preparing index';
    });
    for (const h of snapshots || []) {
      const field = list.querySelector(`[data-health="${h.profile_rowid}"]`);
      if (!field) continue;
      tested.delete(h.profile_rowid);
      const ok = h.status === 'healthy';
      field.className = ok ? 'muted-text accent-text' : 'muted-text warn-text';
      const message = ok
        ? testMessage({ ...h, ok })
        : (h.status === 'degraded' ? 'Degraded' : 'Offline') + (h.last_error ? ' · ' + troubleshooting(h.last_error) : '');
      if (field.textContent !== message) field.textContent = message;
    }
  }

  function row(p, ids) {
    const id = p.profile_rowid;
    const position = ids.indexOf(id);
    const primary = position === 0;
    const fallback = position > 0;
    const badge = primary ? 'Primary' : fallback ? 'Fallback ' + position : 'Saved';
    const name = esc(p.profile_id);
    const button = (op, text, label = text, cls = 'btn btn-secondary btn-sm', title = label) =>
      `<button type="button" class="${cls}" data-action="${op}" aria-label="${label} · ${name}" title="${title}">${text}</button>`;
    return `<div class="model-row" data-model="${id}" role="group" aria-label="${name} · ${badge}">
      <div class="model-name-row">
        <span class="badge ${primary ? 'badge-accent' : fallback ? 'badge-info' : ''}">${badge}</span>
        <strong>${name}</strong>
        ${p.profile_revision > 1 ? `<span class="muted-text">v${p.profile_revision}</span>` : ''}
        ${p.options?.modalities?.includes('image') ? '<span class="muted-text">Vision</span>' : ''}
        ${p.has_api_key ? '<span class="muted-text">API key saved</span>' : ''}
        <span class="model-order">
          ${button('credentials', 'API key', 'Edit API key', 'text-btn')}
          ${button('limits', 'Limits', 'Edit model limits', 'text-btn', 'Edit timeouts, retries and output limits')}
          ${position > 1 ? button('up', '↑', 'Move fallback up', 'icon-btn') : ''}
          ${fallback && position < ids.length - 1 ? button('down', '↓', 'Move fallback down', 'icon-btn') : ''}
          ${button('copy', '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" aria-hidden="true"><rect x="8" y="8" width="12" height="13" rx="2"/><path d="M5 16H4a1 1 0 0 1-1-1V5a2 2 0 0 1 2-2h10a1 1 0 0 1 1 1v1"/></svg>', 'Copy settings', 'icon-btn', 'Add a model using these settings')}
        </span>
      </div>
      <div class="model-endpoint mono">${p.model_id !== p.profile_id ? esc(p.model_id) + ' · ' : ''}${esc(p.endpoint).replaceAll('/', '/<wbr>')}</div>
      <div class="model-state">
        <span class="muted-text" data-health="${id}" role="status">${tested.has(id) ? 'Tested before save' : 'Untested'}</span>
        ${p.role === 'embeddings' && position >= 0 ? `<span class="muted-text" data-index="${id}"></span>` : ''}
      </div>
      <div class="model-actions">
        ${button('test', 'Test')}
        ${!primary ? button('primary', 'Set primary') : ''}
        ${primary ? button('off', 'Disable role') : fallback ? button('remove', 'Remove fallback') : ids.length ? button('fallback', 'Use as fallback') : ''}
        ${button('delete', '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" aria-hidden="true"><path d="M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7"/></svg>', 'Delete model', 'icon-btn')}
      </div>
    </div>`;
  }

  function render(mc) {
    config = mc;
    $('btn-add-model').disabled = false;
    list.innerHTML = Object.entries(roles).map(([key, info]) => {
      const ids = route(mc, key);
      const profiles = (mc.profiles || []).filter((p) => p.role === key);
      const active = ids.map((id) => profiles.find((p) => p.profile_rowid === id)).filter(Boolean);
      const saved = profiles.filter((p) => !ids.includes(p.profile_rowid));
      return `<section class="panel model-group" aria-labelledby="heading-${key}">
        <div class="panel-head">
          <h2 id="heading-${key}">${info.title}</h2>
          <button type="button" class="btn btn-secondary btn-sm" data-add-role="${key}">${ids.length ? 'Add fallback' : key === 'summarizer' ? 'Add summarizer' : 'Add embedding model'}</button>
        </div>
        <p class="panel-note">${ids.length ? info.fallback : info.intro}</p>
        ${saved.length && !ids.length ? '<p class="muted-text">Choose a primary to enable this role.</p>' : ''}
        ${[...active, ...saved].map((p) => row(p, ids)).join('')}
      </section>`;
    }).join('');
    health(mc.health, mc.ready_embeddings, mc.model_diagnostics, mc.profiles || []);
  }

  async function changed(message) {
    toast(message);
    await refreshStatus();
  }

  async function changeRoute(p, ids, revision) {
    await api('/api/models/chain', {
      method: 'PUT',
      body: JSON.stringify({ role: p.role, profile_rowids: ids, config_revision: revision }),
    });
  }

  function editCredentials(p) {
    const revision = config.config_revision;
    const editor = $('modal-model-credentials');
    const fields = $('model-credentials-form');
    const source = $('model-edit-source');
    const token = $('model-edit-key');
    const variable = $('model-edit-env');
    const submit = $('save-model-credentials');
    fields.reset();
    $('model-credentials-name').textContent = roles[p.role].title + ' · ' + p.profile_id;
    $('model-credentials-url').textContent = p.model_id + ' · ' + p.endpoint;
    $('model-credentials-current').textContent = p.has_api_key ? 'This model has a saved API key.'
      : p.options?.api_key_env ? 'Currently using ' + p.options.api_key_env : 'This model has no API key.';
    source.onchange = () => {
      token.value = '';
      token.disabled = source.value !== 'direct';
      variable.disabled = source.value !== 'env';
      token.closest('label').classList.toggle('hidden', token.disabled);
      variable.closest('label').classList.toggle('hidden', variable.disabled);
      $('model-credentials-note').textContent = {
        direct: $('model-key-storage').textContent,
        env: $('model-key-hint').textContent,
        none: 'Remove authentication for this model. Future requests will be sent without a key.',
      }[source.value];
      submit.textContent = source.value === 'none' ? 'Remove API key' : 'Save API key';
    };
    source.onchange();
    editor.onclose = () => fields.reset();
    editor.oncancel = (event) => {
      if (fields.inert) event.preventDefault();
    };
    fields.onsubmit = async (event) => {
      event.preventDefault();
      if (fields.inert) return;
      const credential = source.value === 'none' ? { clear: true }
        : source.value === 'env' ? { api_key_env: variable.value.trim() } : { api_key: token.value.trim() };
      fields.inert = submit.disabled = true;
      try {
        await api(`/api/models/${p.profile_rowid}/credentials`, {
          method: 'PUT',
          body: JSON.stringify({ config_revision: revision, ...credential }),
        });
        tested.delete(p.profile_rowid);
        editor.close();
        await changed(credential.clear ? 'Model API key removed' : 'Model API key updated');
      } catch (err) {
        if (err.status === 409 || err.status === 404) {
          editor.close();
          await loadSystemView();
        }
        toast(err.message, 'err');
      } finally {
        fields.inert = submit.disabled = false;
      }
    };
    editor.showModal();
    token.focus();
  }

  function tune(p) {
    const revision = config.config_revision;
    $('model-limits-name').textContent = roles[p.role].title + ' · ' + p.profile_id;
    $('model-limits-url').textContent = p.model_id + ' · ' + p.endpoint;
    editLimits.scope(p.role, p.options?.modalities?.includes('image'));
    editLimits.load(p.options?.limits);
    limitsSave.disabled = false;
    limitsForm.onsubmit = async (event) => {
      event.preventDefault();
      if (limitsSave.disabled) return;
      limitsForm.inert = limitsSave.disabled = true;
      limitsSave.textContent = 'Saving…';
      try {
        await api(`/api/models/${p.profile_rowid}/limits`, {
          method: 'PUT',
          body: JSON.stringify({ config_revision: revision, limits: editLimits.values() }),
        });
        limitsDialog.close();
        await changed('Model limits saved');
        list.querySelector(`[data-model="${p.profile_rowid}"] [data-action=limits]`)?.focus({ preventScroll: true });
      } catch (err) {
        if (err.status === 409 || err.status === 404) {
          limitsDialog.close();
          await loadSystemView();
        }
        toast(err.message, 'err');
      } finally {
        limitsForm.inert = limitsSave.disabled = false;
        limitsSave.textContent = 'Save limits';
      }
    };
    limitsDialog.showModal();
    limitsForm.querySelector('.modal-body').scrollTop = 0;
  }
  limitsDialog.oncancel = (event) => {
    if (limitsForm.inert) event.preventDefault();
  };

  function confirmAction(p, op, ids) {
    const revision = config.config_revision;
    const info = roles[p.role];
    const pos = ids.indexOf(p.profile_rowid);
    const name = (id) => {
      const profile = config.profiles.find((m) => m.profile_rowid === id);
      return profile ? '“' + profile.profile_id + '”' : 'The other model';
    };
    const access = 'Existing folder permissions apply. This model can receive filenames and metadata. ' +
      (p.role === 'embeddings' ? 'It can also receive search queries. ' + info.fallback : info.fallback);
    let label, impact;
    switch (op) {
      case 'delete':
        label = 'Delete model';
        impact = 'CyberData removes this profile and its folder access. ' +
          (p.role === 'embeddings' ? 'Its embedding index will be deleted.' : 'Existing summaries will stay searchable.') +
          ' Your originals and model server stay intact.';
        if (pos === 0) impact += ids.length > 1 ? ` ${name(ids[1])} becomes primary.` : ' ' + info.disabled;
        break;
      case 'off':
        label = 'Disable role';
        impact = `${info.disabled} The primary and all fallbacks will stay saved. Select a primary to enable this role again.`;
        ids = [];
        break;
      case 'primary':
        label = 'Set primary';
        impact = access;
        if (ids.length) impact = `${name(ids[0])} ${pos > 0 ? 'becomes fallback ' + pos : 'moves to Saved'}. ` + impact;
        if (pos > 0) ids[pos] = ids[0];
        ids[0] = p.profile_rowid;
        break;
      case 'fallback':
        label = 'Use as fallback';
        impact = access;
        ids.push(p.profile_rowid);
        break;
    }
    $('model-action-title').textContent = label + '?';
    $('model-action-target').textContent = [info.title, p.profile_id, p.model_id !== p.profile_id && p.model_id, p.endpoint]
      .filter(Boolean).join(' · ');
    $('model-action-impact').textContent = impact;
    confirm.textContent = label;
    confirm.className = 'btn ' + (op === 'delete' ? 'btn-danger' : 'btn-primary');
    $('model-action-form').onsubmit = async (event) => {
      event.preventDefault();
      if (confirm.disabled) return;
      confirm.disabled = true;
      try {
        if (op === 'delete') await api(`/api/models/${p.profile_rowid}?config_revision=${revision}`, { method: 'DELETE' });
        else await changeRoute(p, ids, revision);
        action.close();
        await changed(op === 'delete' ? 'Model deleted' : info.title + ' settings updated');
      } catch (err) {
        action.close();
        toast(err.message, 'err');
        await loadSystemView();
      } finally {
        confirm.disabled = false;
      }
    };
    action.showModal();
  }

  list.onclick = async (event) => {
    const btn = event.target.closest('button');
    if (!btn) return;
    if (btn.dataset.addRole) return open(btn.dataset.addRole, 'fallback');
    const op = btn.dataset.action;
    if (!op) return;
    const id = Number(btn.closest('[data-model]').dataset.model);
    const p = config.profiles.find((m) => m.profile_rowid === id);
    if (op === 'copy') return open(p.role, 'saved', p);
    if (op === 'credentials') return editCredentials(p);
    if (op === 'limits') return tune(p);
    const ids = route(config, p.role);
    if (!['test', 'remove', 'up', 'down'].includes(op)) return confirmAction(p, op, ids);
    btn.disabled = true;
    try {
      if (op === 'test') {
        btn.textContent = 'Testing…';
        const res = await api(`/api/models/${id}/test`, { method: 'POST' });
        toast(testMessage(res), res.ok ? 'ok' : 'err');
        await refreshStatus();
      } else {
        const pos = ids.indexOf(id);
        ids.splice(pos, 1);
        if (op !== 'remove') ids.splice(pos + (op === 'up' ? -1 : 1), 0, id);
        await changeRoute(p, ids, config.config_revision);
        await changed(op === 'remove' ? 'Fallback moved to Saved' : 'Fallback order updated');
        list.querySelector(`[data-model="${id}"] [data-action="${op}"]`)?.focus();
      }
    } catch (err) {
      toast(err.message, 'err');
      if (err.status === 409 || err.status === 404) await loadSystemView();
    } finally {
      btn.disabled = false;
      if (op === 'test') btn.textContent = 'Test';
    }
  };

  function describePlacement() {
    const ids = route(draft, role.value);
    const current = draft.profiles?.find((p) => p.profile_rowid === ids[0]);
    const detail = placement.value === 'fallback' ? roles[role.value].fallback + ' '
      : current ? `“${current.profile_id}” moves to Saved. Existing fallbacks stay in order. ` : '';
    $('model-placement-hint').textContent = placement.value === 'saved'
      ? 'Keep this model inactive until you choose it as a primary or fallback.'
      : detail + 'Starts with filenames and metadata. Review access in Folders.' +
        (role.value === 'embeddings' ? ' Searches can send queries to this server.' : '');
  }

  function setRole(preferred) {
    const embeddings = role.value === 'embeddings';
    for (const option of adapter.options) option.disabled = (option.value === 'openai_chat') === embeddings;
    adapter.value = embeddings ? 'openai_embeddings' : 'openai_chat';
    $('model-vision').closest('label').classList.toggle('hidden', embeddings);
    $('model-vision').checked = false;
    limits.scope(role.value, false);
    const active = route(draft, role.value).length > 0;
    placement.querySelector('[value=fallback]').disabled = !active;
    placement.value = preferred === 'saved' || active ? preferred || 'saved' : 'primary';
    describePlacement();
    setAdapter();
  }

  function setAdapter() {
    const path = paths[adapter.value];
    // Preserve custom provider paths when switching a connection to another role.
    endpoint.value = endpoint.value.replace(/\/(v1\/chat\/completions|v1\/embeddings|v2\/embed)\/?$/, path);
    $('model-url-hint').textContent = `Enter a base URL or the full endpoint. A base URL uses ${path}.`;
  }

  function manualEntry(manual) {
    modelID.classList.toggle('hidden', !manual);
    modelID.disabled = !manual;
    choices.classList.toggle('hidden', manual);
    choices.disabled = manual;
    $('model-id-label').htmlFor = manual ? modelID.id : choices.id;
  }

  function resetProbe() {
    testPassed = false;
    pendingRequest?.abort();
    pendingRequest = null;
    test.disabled = save.disabled = discover.disabled = false;
    test.textContent = 'Test connection';
    discover.textContent = 'Find models';
    probe.className = 'model-probe';
    probe.textContent = 'Tests use synthetic data only.';
    form.querySelector('.modal-error')?.remove();
  }

  function showKeySource() {
    const mode = keySource.value;
    key.disabled = mode !== 'direct';
    keyEnv.disabled = mode !== 'env';
    if (key.disabled) key.value = '';
    if (keyEnv.disabled) keyEnv.value = '';
    $('model-key-direct').classList.toggle('hidden', key.disabled);
    $('model-key-variable').classList.toggle('hidden', keyEnv.disabled);
    $('model-key-storage').classList.toggle('hidden', mode !== 'direct' && mode !== 'saved');
  }

  function open(selectedRole, preferred, source) {
    draft = config;
    form.reset();
    advanced.open = false;
    $('model-auth').open = false;
    status.textContent = '';
    manualEntry(true);
    resetProbe();
    role.value = selectedRole;
    setRole(preferred);
    copiedProfile = source;
    savedKey.disabled = savedKey.hidden = !source?.has_api_key;
    keySource.value = 'direct';
    const hint = $('model-copy-hint');
    hint.classList.toggle('hidden', !source);
    if (source) {
      hint.textContent = 'Saving creates a new profile with separate folder permissions. The original stays unchanged.';
      adapter.value = source.adapter;
      setAdapter();
      endpoint.value = source.endpoint;
      modelID.value = source.model_id;
      $('model-profile-id').value = source.profile_id;
      $('model-vision').checked = source.options?.modalities?.includes('image') || false;
      const variable = source.options?.api_key_env;
      if (source.has_api_key) {
        $('model-auth').open = true;
        keySource.value = 'saved';
      } else if (variable) {
        keySource.value = 'env';
        $('model-auth').open = true;
        if (/^CYBERDATA_MODEL_[A-Z0-9_]+$/.test(variable)) {
          keyEnv.value = variable;
        } else hint.textContent += ' Set a new API key variable for this connection.';
      }
    }
    limits.scope(role.value, $('model-vision').checked);
    showKeySource();
    limits.load(source?.options?.limits);
    dialog.showModal();
  }

  $('btn-add-model').onclick = () => open(route(config, 'summarizer').length && !route(config, 'embeddings').length ? 'embeddings' : 'summarizer');
  role.onchange = () => setRole();
  $('model-vision').onchange = (event) => limits.scope(role.value, event.target.checked);
  adapter.onchange = setAdapter;
  placement.onchange = describePlacement;
  keyEnv.oninvalid = () => { $('model-auth').open = true; };
  choices.onchange = () => {
    if (!choices.value) {
      status.textContent = '';
      manualEntry(true);
      modelID.focus();
    }
  };
  dialog.onclose = () => {
    key.value = '';
    resetProbe();
  };
  dialog.oncancel = (event) => {
    if (form.inert) event.preventDefault();
  };
  form.oninput = (event) => {
    if (event.target === placement || event.target === $('model-profile-id')) return;
    if (event.target === keySource) showKeySource();
    if ([endpoint, adapter, role].includes(event.target) && copiedProfile) {
      if (keySource.value === 'saved' || (keySource.value === 'env' && keyEnv.value === copiedProfile.options?.api_key_env)) {
        keySource.value = 'direct';
        showKeySource();
        $('model-copy-hint').textContent += ' Connection changed. Re-enter credentials if needed.';
      }
      savedKey.disabled = savedKey.hidden = true;
      copiedProfile = null;
    }
    resetProbe();
    if ([endpoint, adapter, key, keyEnv, keySource, role].includes(event.target)) {
      manualEntry(true);
      status.textContent = '';
    }
  };

  function connection() {
    const data = { role: role.value, adapter: adapter.value, endpoint: endpoint.value.trim() };
    if (keySource.value === 'saved') data.api_key_profile_rowid = copiedProfile.profile_rowid;
    if (keySource.value === 'env') data.api_key_env = keyEnv.value.trim();
    if (keySource.value === 'direct' && key.value.trim()) data.api_key = key.value.trim();
    return data;
  }

  function payload() {
    return {
      ...connection(),
      profile_id: $('model-profile-id').value.trim(),
      model_id: choices.disabled ? modelID.value.trim() : choices.value,
      modalities: role.value === 'embeddings' ? [] : $('model-vision').checked ? ['text', 'image'] : ['text'],
      placement: placement.value,
      limits: limits.values(),
      config_revision: draft.config_revision,
    };
  }

  async function check(find) {
    if (find ? !endpoint.reportValidity() || !keyEnv.reportValidity() : !form.reportValidity()) return;
    resetProbe();
    const request = new AbortController();
    pendingRequest = request;
    test.disabled = save.disabled = discover.disabled = true;
    if (find) {
      discover.textContent = 'Finding…';
      status.textContent = '';
    } else {
      test.textContent = 'Testing…';
      probe.textContent = 'Waiting for a response…';
    }
    try {
      const result = await api(find ? '/api/models/discover' : '/api/models/test', {
        method: 'POST',
        body: JSON.stringify(find ? connection() : payload()),
        signal: request.signal,
      });
      if (request.signal.aborted) return;
      if (find) {
        if (!result.model_ids?.length) throw new Error('The server listed no models.');
        const current = choices.disabled ? modelID.value.trim() : choices.value;
        const prompt = new Option('Choose a model…', '');
        prompt.disabled = true;
        choices.replaceChildren(prompt, ...result.model_ids.map((id) => new Option(id, id)), new Option('Enter ID manually…', ''));
        if (result.model_ids.includes(current)) choices.value = current;
        else choices.selectedIndex = result.model_ids.length === 1 ? 1 : 0;
        manualEntry(false);
        status.textContent = 'Choose a model for this role and test the connection.';
        choices.focus();
      } else {
        testPassed = result.ok;
        probe.textContent = testMessage(result);
        probe.classList.add(result.ok ? 'accent-text' : 'warn-text');
      }
    } catch (err) {
      if (request.signal.aborted) return;
      if (find) {
        manualEntry(true);
        status.textContent = err.message;
      } else {
        probe.textContent = troubleshooting(err.message);
        probe.classList.add('warn-text');
      }
    } finally {
      if (!request.signal.aborted) {
        pendingRequest = null;
        test.disabled = save.disabled = discover.disabled = false;
        test.textContent = 'Test connection';
        discover.textContent = 'Find models';
      }
    }
  }
  discover.onclick = () => check(true);
  test.onclick = () => check(false);
  form.onsubmit = async (event) => {
    event.preventDefault();
    if (save.disabled) return;
    const body = JSON.stringify(payload());
    form.inert = save.disabled = true;
    save.textContent = 'Saving…';
    try {
      const added = await api('/api/models', { method: 'POST', body });
      if (testPassed && added.profile_rowid) tested.add(added.profile_rowid);
      dialog.close();
      await changed('Model saved');
    } catch (err) {
      if (err.status === 409) {
        await loadSystemView();
        draft = config;
        const active = route(draft, role.value).length > 0;
        placement.querySelector('[value=fallback]').disabled = !active;
        placement.value = 'saved';
        describePlacement();
      }
      toast(err.message, 'err');
    } finally {
      form.inert = save.disabled = false;
      save.textContent = 'Save model';
    }
  };
  return { render, health };
}
