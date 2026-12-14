// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

const $ = (id) => document.getElementById(id);
const modes = {
  auto: 'Automatic HTTPS',
  custom: 'Custom HTTPS',
  loopback: 'Loopback HTTP',
  vpn_http: 'VPN · HTTP',
};
const actions = { create: 'Create key', update: 'Save folders', rotate: 'Rotate key', revoke: 'Revoke key' };

export function remoteAccess({ state, api, copyText, toast, refreshStatus }) {
  const editor = $('access-editor'), issued = $('access-issued'), guide = $('access-guide');
  const save = $('access-confirm'), error = $('access-editor-error');
  let info, selected, action, request = 0, saving = false;
  const roots = () => (state.status?.roots || []).filter((root) => root.enabled);
  const visible = (id, show) => $(id).classList.toggle('hidden', !show);

  function listener(kind, endpoint, mode) {
    const badge = $('access-' + kind + '-mode');
    badge.textContent = endpoint ? modes[mode] : 'Off';
    badge.className = 'badge' + (!endpoint ? '' : mode === 'vpn_http' ? ' badge-warn' : ' badge-accent');
    $('access-' + kind + '-url').textContent = endpoint || (kind === 'admin' ? 'Local dashboard only' : 'No network listener');
  }

  function display() {
    const enabled = !!info.mcp_endpoint;
    listener('mcp', info.mcp_endpoint, info.mcp_mode);
    listener('admin', info.admin_endpoint, info.admin_mode);
    visible('access-copy-url', enabled);
    visible('access-client', enabled);
    visible('access-ca', !!info.ca_sha256);
    $('access-fingerprint').textContent = info.ca_sha256;
    $('access-mcp-note').textContent = !enabled
      ? 'Use Server setup to enable remote agents. The local stdio relay stays available.'
      : info.mcp_mode === 'vpn_http'
        ? 'Unencrypted HTTP. Restrict this port to the VPN. CyberData cannot verify the tunnel.'
        : info.mcp_mode === 'loopback'
          ? 'Use an SSH tunnel or a same-host HTTPS proxy to reach this port remotely.'
          : 'Streamable HTTP over TLS. Every request needs a bearer key.';
    $('access-mcp-note').classList.toggle('warn-text', info.mcp_mode === 'vpn_http');
    $('access-admin-note').textContent = !info.admin_endpoint
      ? 'Use Server setup for browser administration on a headless host.'
      : 'Sign in with a separate administrator key. Sessions last up to eight hours.';
    const available = roots();
    visible('access-create', info.managed_keys && available.length > 0);
    visible('access-add-folder', info.managed_keys && !available.length);
    $('access-key-note').textContent = !enabled
      ? 'Start the MCP listener to share folders with other machines.'
      : !info.managed_keys
        ? 'Keys are managed in the server configuration. Set http_mcp.managed_keys to true and restart to create keys here.'
        : !available.length
          ? 'Add a folder on this server before issuing your first key.'
          : !info.keys.length
            ? 'No agents have access yet. Create a key and choose the folders it can read.'
            : 'Each new key grants read-only access to its selected folders. Changes apply to the next request.';
    $('access-count').textContent = info.keys.length;
    const list = $('access-key-list');
    list.replaceChildren();
    for (const key of info.keys) {
      const row = document.createElement('div');
      row.className = 'access-row';
      const identity = document.createElement('div');
      const name = document.createElement('strong');
      name.textContent = key.name;
      const role = document.createElement('small');
      role.textContent = key.operator ? 'Model operator' : 'Read only';
      if (key.operator) role.className = 'warn-text';
      identity.append(name, role);
      const folders = document.createElement('div');
      folders.className = 'access-scope';
      for (const id of key.allowed_roots) {
        const root = available.find((item) => item.root_id === id);
        const tag = document.createElement('span');
        tag.textContent = root ? root.label : 'Unavailable · ' + id;
        tag.title = root ? root.absolute_path + ' · ' + id : id;
        if (!root) tag.className = 'warn-text';
        folders.append(tag);
      }
      const controls = document.createElement('div');
      controls.className = 'access-actions';
      if (key.managed) {
        for (const [op, label] of [['update', 'Edit folders'], ['rotate', 'Rotate'], ['revoke', 'Revoke']]) {
          const button = document.createElement('button');
          button.type = 'button';
          button.className = 'text-btn';
          button.textContent = label;
          button.setAttribute('aria-label', label + ' · ' + key.name);
          button.onclick = () => edit(op, key);
          controls.append(button);
        }
      } else controls.textContent = 'Configured in YAML';
      row.append(identity, folders, controls);
      list.append(row);
    }
    const ids = $('folder-ids-list');
    visible('folder-ids', available.length);
    const shared = new Set(info.keys.flatMap((item) => item.allowed_roots));
    ids.replaceChildren();
    for (const root of available) {
      const row = document.createElement('div');
      const label = document.createElement('span');
      label.textContent = root.label;
      label.title = root.absolute_path;
      const id = document.createElement('code');
      id.textContent = root.root_id;
      const tag = document.createElement('span');
      tag.textContent = shared.has(root.root_id) ? 'Shared' : 'Local only';
      tag.className = shared.has(root.root_id) ? 'accent-text' : 'meta-label';
      row.append(label, id, tag);
      ids.append(row);
    }
    if (enabled) clientSetup();
  }

  async function load() {
    const id = ++request;
    try {
      const result = await api('/api/access');
      if (request !== id) return;
      info = result;
      display();
      visible('access-error', false);
      visible('access-content', true);
    } catch (err) {
      if (request !== id) return;
      visible('access-content', false);
      const retry = document.createElement('button');
      retry.className = 'text-btn';
      retry.textContent = 'Try again';
      retry.onclick = load;
      $('access-error').replaceChildren('Could not load remote access. ', retry);
      visible('access-error', true);
    }
  }

  function clientSetup() {
    const format = $('access-format').value, url = JSON.stringify(info.mcp_endpoint);
    const auto = info.mcp_mode === 'auto';
    const instructions = 'Set CYBERDATA_MCP_KEY on the client to its agent key. ';
    if (format === 'hermes') {
      $('access-file').textContent = 'config.yaml';
      $('access-instructions').textContent = instructions + (auto
        ? 'Download the CA and replace its path below with the file location on the client.'
        : 'Merge this entry into the active Hermes profile.');
      const ca = auto ? '\n    ssl_verify: "/absolute/path/to/CyberData-CA.pem"' : '';
      $('access-snippet').textContent = 'mcp_servers:\n  cyberdata_nas:\n    url: ' + url + ca +
        '\n    headers:\n      Authorization: "Bearer ${CYBERDATA_MCP_KEY}"';
      $('access-test').textContent = 'Run hermes mcp test cyberdata_nas to check the connection.';
    } else if (format === 'codex') {
      $('access-file').textContent = 'config.toml';
      $('access-instructions').textContent = instructions + (auto
        ? 'Trust the verified CA on that machine first.'
        : 'Add this server to the Codex configuration.');
      $('access-snippet').textContent = '[mcp_servers.cyberdata_nas]\nurl = ' + url + '\nbearer_token_env_var = "CYBERDATA_MCP_KEY"';
      $('access-test').textContent = 'Start a fresh session and ask Codex to check get_index_status.';
    } else {
      $('access-file').textContent = 'Streamable HTTP';
      $('access-instructions').textContent = 'Use a native MCP client with bearer headers. ' + (auto ? 'Trust the verified CA on the client first.' : '');
      $('access-snippet').textContent = info.mcp_endpoint + '\nAuthorization: Bearer <agent-key>';
      $('access-test').textContent = 'Replace <agent-key> with the scoped key. Keep it out of URLs and chat.';
    }
    if (info.mcp_mode === 'loopback') $('access-test').textContent += ' For a reverse proxy, substitute its HTTPS URL.';
  }

  function edit(op, key) {
    action = op;
    selected = key;
    const pick = op === 'create' || op === 'update';
    $('access-action-title').textContent = op === 'create' ? 'New API key' : op === 'update' ? 'Edit folders' : actions[op];
    $('access-name').value = '';
    $('access-name').disabled = op !== 'create';
    visible('access-name-field', op === 'create');
    visible('access-folders', pick);
    visible('access-editor-error', false);
    $('access-impact').textContent = pick
      ? (key ? 'Choose what “' + key.name + '” can read. Changes apply immediately.' :
        'Select at least one folder. Agents can read original documents even in folders indexed by filename only.')
      : (op === 'rotate' ? 'Replace the key for “' + key.name + '”? Update its clients with the new key.' :
        'Remove access for “' + key.name + '”? This cannot be undone.') + ' The current key will stop working immediately.';
    const options = $('access-options');
    options.replaceChildren();
    if (pick) {
      for (const root of roots()) {
        const label = document.createElement('label');
        const checkbox = document.createElement('input');
        checkbox.type = 'checkbox';
        checkbox.name = 'folder';
        checkbox.value = root.root_id;
        checkbox.checked = !!key?.allowed_roots.includes(root.root_id);
        const text = document.createElement('span');
        text.append(root.label);
        const path = document.createElement('small');
        path.textContent = root.absolute_path + ' · ' + root.root_id;
        text.append(path);
        label.append(checkbox, text);
        options.append(label);
      }
      if (!options.children.length) options.textContent = 'Add a watched folder first.';
    }
    save.textContent = actions[op];
    save.className = 'btn ' + (pick ? 'btn-primary' : 'btn-danger');
    editor.showModal();
    if (op === 'create') $('access-name').focus();
  }

  $('access-edit-form').onsubmit = async (event) => {
    event.preventDefault();
    if (saving) return;
    const allowed_roots = Array.from($('access-options').querySelectorAll(':checked'), (item) => item.value);
    const pick = action === 'create' || action === 'update';
    const name = selected?.name || $('access-name').value.trim();
    const showError = (message) => {
      error.textContent = message;
      visible('access-editor-error', true);
      error.scrollIntoView({block: 'nearest'});
    };
    if (!name) return showError('Enter a key name.');
    if (pick && !allowed_roots.length) return showError('Choose at least one folder.');
    const path = '/api/access/keys' + (selected ? '/' + encodeURIComponent(selected.id) : '') + (action === 'rotate' ? '/rotate' : '');
    const method = action === 'revoke' ? 'DELETE' : action === 'update' ? 'PUT' : 'POST';
    const body = action === 'create' ? { name, allowed_roots } : action === 'update' ? { allowed_roots } : {};
    saving = save.disabled = $('access-cancel').disabled = true;
    save.textContent = 'Saving…';
    try {
      // A credential-issuing request must never be retried automatically.
      const result = await api(path, { method, body: JSON.stringify(body) }, false);
      editor.close();
      if (result.token) {
        $('access-issued-note').textContent = 'The new key for “' + name + '” will only be shown once.';
        $('access-secret').textContent = result.token;
        $('access-copy-key').textContent = 'Copy key';
        issued.showModal();
      } else toast(action === 'revoke' ? 'Access revoked' : 'Folder access updated');
      await Promise.all([load(), refreshStatus()]);
    } catch (err) {
      showError(err.message);
    } finally {
      saving = save.disabled = $('access-cancel').disabled = false;
      save.textContent = actions[action];
    }
  };
  editor.oncancel = (e) => { if (saving) e.preventDefault(); };
  $('access-cancel').onclick = () => editor.close();
  $('access-create').onclick = () => edit('create');
  $('access-refresh').onclick = () => Promise.all([load(), refreshStatus()]);
  $('access-format').onchange = clientSetup;
  $('access-copy-url').onclick = () => copyText(info.mcp_endpoint, 'Copied MCP URL');
  $('access-copy-client').onclick = () => copyText($('access-snippet').textContent, 'Copied client setup');
  $('access-copy-key').onclick = async () => {
    try {
      await navigator.clipboard.writeText($('access-secret').textContent);
      $('access-copy-key').textContent = 'Copied';
    } catch {
      $('access-copy-key').textContent = 'Select the key to copy';
    }
  };
  issued.onclose = () => { $('access-secret').textContent = ''; };
  window.addEventListener('pagehide', () => { if (issued.open) issued.close(); });

  function validAddress(address, vpn) {
    // Reject abbreviated IPv4, unspecified addresses and non-IP input.
    let host;
    try {
      host = new URL('https://' + address).hostname;
    } catch {
      return false;
    }
    if (address.startsWith('[')) {
      if (!/^\[[a-f0-9:.]+\]$/i.test(address) || host === '[::]') return false;
      return !vpn || /^\[f[cd]/i.test(host);
    }
    if (address !== host || !/^\d+([.]\d+){3}$/.test(host) || host === '0.0.0.0') return false;
    const [a, b] = host.split('.').map(Number);
    return !vpn || a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168)
      || (a === 100 && b >= 64 && b <= 127);
  }

  function renderGuide() {
    const mode = $('guide-mode').value;
    const host = $('guide-host').value.trim();
    const address = host.includes(':') ? '[' + host + ']' : host;
    const ip = validAddress(address, mode === 'vpn_http');
    $('guide-copy').textContent = 'Copy example';
    const custom = mode === 'custom';
    const paths = custom ? '\n  tls_cert_file: /etc/cyberdata/fullchain.pem\n  tls_key_file: /etc/cyberdata/privkey.pem' : '';
    $('guide-hint').textContent = {
      auto: 'CyberData issues certificates on startup. Transfer tls/ca.pem over SSH and verify its fingerprint before signing in.',
      custom: 'Replace both PEM paths. If the certificate uses a DNS name, set server_name in each listener to that name.',
      vpn_http: 'HTTP sends keys and documents in clear text. Use only a dedicated VPN address with firewall restrictions. Administration uses automatic HTTPS.',
      loopback: 'Forward 127.0.0.1:8767 over SSH. Administration uses automatic HTTPS on the server IP.',
    }[mode];
    $('guide-hint').classList.toggle('warn-text', mode === 'vpn_http');
    $('guide-copy').disabled = !ip;
    $('guide-code').textContent = ip
      ? 'remote_admin:\n  enabled: true\n  listen: "' + address + ':8768"\n  tls_mode: ' + (custom ? 'custom' : 'auto') +
        paths + '\n  auth_token_env: CYBERDATA_ADMIN_KEY\nhttp_mcp:\n  enabled: true\n  listen: "' +
        (mode === 'loopback' ? '127.0.0.1' : address) + ':8767"\n  tls_mode: ' + mode + paths + '\n  managed_keys: true'
      : mode === 'vpn_http' ? 'Enter a private or VPN IP address assigned to the server.' : 'Enter the IP address assigned to the server.';
  }
  $('guide-mode').onchange = $('guide-host').oninput = renderGuide;
  $('access-guide-form').onsubmit = (event) => event.preventDefault();
  $('guide-copy').onclick = async () => {
    try {
      await navigator.clipboard.writeText($('guide-code').textContent);
      $('guide-copy').textContent = 'Copied';
    } catch {
      $('guide-copy').textContent = 'Select the example to copy';
    }
  };
  $('access-setup').onclick = () => {
    $('guide-copy').textContent = 'Copy example';
    $('guide-mode').value = info?.mcp_endpoint ? info.mcp_mode : 'auto';
    $('guide-host').value = state.remote ? location.hostname.replace(/^\[|\]$/g, '') : '';
    renderGuide();
    guide.showModal();
  };
  return {load};
}
