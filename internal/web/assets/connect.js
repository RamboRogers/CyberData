// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

const $ = (id) => document.getElementById(id);
const clients = {
  hermes: 'Hermes',
  codex: 'Codex',
  'claude-code': 'Claude Code',
  'claude-desktop': 'Claude Desktop',
};

export function agentSetup({ state, api, copyText }) {
  const install = $('agent-install'),
    remove = $('agent-remove'),
    test = $('agent-test');
  const profile = $('agent-profile'),
    message = $('agent-message'),
    intro = $('agent-intro');
  let status,
    offline = true,
    saving = false,
    testing = false,
    requestID = 0;

  function controls() {
    for (const tab of document.querySelectorAll('#mcp-client-tabs button')) tab.disabled = saving;
    profile.disabled = offline || saving;
    install.disabled = offline || saving || !status?.needs_install;
    remove.disabled = offline || saving || !status?.managed;
    test.disabled = offline || testing;
  }

  function showProfiles(names) {
    $('agent-profile-field').classList.toggle('hidden', state.activeMCPClient !== 'hermes' || !names?.length);
    if (names?.length) {
      const selected = status?.profile || profile.value;
      profile.replaceChildren(...names.map((name) => new Option(name, name, false, name === selected)));
    }
  }

  function display(client) {
    const desktop = client === 'claude-desktop';
    const pending = status.needs_install;
    const version = $('agent-version');
    version.textContent = pending
      ? 'v' + status.version
      : desktop
        ? status.mcp === 'existing'
          ? 'Existing entry'
          : 'MCP configured'
        : 'Installed · v' + status.version;
    version.className = 'badge' + (pending ? '' : ' badge-accent');
    intro.textContent = desktop
      ? 'Install the local MCP connection here. To add the skill, download the ZIP and upload it in Claude’s Plugins or Skills settings.'
      : client === 'hermes'
        ? 'The skill guides document searches. A removable rule in SOUL.md tells Hermes to search locally first.'
        : 'Give ' +
          clients[client] +
          ' a local search connection and a skill for finding documents and citing source passages.';

    $('agent-files').classList.remove('hidden');
    $('agent-skill').classList.toggle('hidden', desktop);
    $('agent-skill-path').textContent = status.skill_path || '';
    $('agent-skill-state').textContent = status.installed_version ? 'v' + status.installed_version : 'New';
    $('agent-config-path').textContent = status.config_path;
    $('agent-mcp-state').textContent = {
      absent: 'New',
      update: 'Update',
      configured: 'Configured',
      existing: 'Existing entry',
    }[status.mcp];
    $('agent-soul').classList.toggle('hidden', !status.soul_path);
    $('agent-soul-path').textContent = status.soul_path || '';
    $('agent-rule').textContent = status.rule || '';

    const notes = [];
    if (status.mcp === 'existing') notes.push('CyberData will keep your existing MCP settings.');
    if (!pending && (!desktop || status.managed_mcp))
      notes.push(
        desktop
          ? 'Restart Claude Desktop to load MCP.'
          : 'Start a new ' + clients[client] + ' conversation to load changes.'
      );
    message.textContent = notes.join(' ');
    install.classList.toggle('hidden', !pending);
    install.textContent = status.managed
      ? 'Update setup'
      : desktop
        ? 'Install MCP'
        : 'Install for ' + clients[client];
    remove.classList.toggle('hidden', !status.managed);
  }

  async function run(action) {
    if (saving || offline) return;
    const request = ++requestID;
    const client = state.activeMCPClient;
    const body = { client };
    if (client === 'hermes') body.profile = profile.value || 'default';
    message.classList.remove('warn-text');
    if (action === 'status') {
      status = null;
      showProfiles();
      $('agent-files').classList.add('hidden');
      $('agent-version').textContent = '';
      intro.textContent = 'Checking local setup…';
      message.textContent = '';
      install.classList.add('hidden');
      remove.classList.add('hidden');
    } else {
      saving = true;
      message.textContent = action === 'install' ? 'Applying setup…' : 'Removing managed files…';
    }
    controls();
    try {
      const result = await api('/api/agents/' + action, { method: 'POST', body: JSON.stringify(body) });
      if (request !== requestID) return;
      status = result;
      showProfiles(status.profiles);
      display(client);
      if (action === 'remove') message.textContent = 'Uninstalled. Changes take effect in a new session.';
    } catch (error) {
      if (request !== requestID) return;
      if (!status) {
        showProfiles(error.profiles);
        intro.textContent =
          'Local setup is unavailable. You can still download the skill and use manual setup.';
      }
      message.textContent = error.message;
      message.classList.add('warn-text');
    } finally {
      if (request === requestID) {
        saving = false;
        controls();
      }
    }
  }

  install.onclick = () => run('install');
  remove.onclick = () => {
    const client = clients[state.activeMCPClient];
    const target = status.profile ? client + ' profile “' + status.profile + '”' : client;
    const detail = status.managed_mcp
      ? 'This includes the local MCP connection.'
      : 'Existing MCP settings stay in place.';
    if (confirm('Remove the setup CyberData added to ' + target + '? ' + detail)) run('remove');
  };
  profile.onchange = () => run('status');
  $('copy-agent-example').onclick = () => copyText($('agent-example').textContent, 'Copied example prompt');
  test.onclick = async () => {
    testing = true;
    controls();
    const result = $('agent-test-result');
    result.textContent = 'Checking the local MCP relay…';
    result.className = 'panel-note';
    try {
      await api('/api/agents/test', { method: 'POST', body: '{}' });
      result.textContent = 'The local MCP relay reached your index.';
      result.classList.add('accent-text');
    } catch (error) {
      result.textContent = error.message;
      result.classList.add('warn-text');
    } finally {
      testing = false;
      controls();
    }
  };

  return {
    update(disconnected, refresh) {
      const reconnect = offline && !disconnected;
      offline = disconnected;
      controls();
      if (refresh || reconnect) run('status');
    },
  };
}
