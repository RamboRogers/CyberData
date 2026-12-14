// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

const $ = (id) => document.getElementById(id);
const input = $('admin-key');
const submit = $('submit');
$('host').textContent = location.host;
if (location.hash === '#expired') {
  $('notice').textContent = 'Your session ended. Sign in again to continue.';
  $('notice').hidden = false;
  history.replaceState(null, '', '/');
}
$('toggle').onclick = () => {
  const show = input.type === 'password';
  input.type = show ? 'text' : 'password';
  $('toggle').textContent = show ? 'Hide' : 'Show';
  $('toggle').setAttribute('aria-pressed', String(show));
};
submit.disabled = false;
$('login').onsubmit = async (event) => {
  event.preventDefault();
  if (submit.disabled) return;
  submit.disabled = true;
  submit.textContent = 'Signing in…';
  $('error').hidden = $('notice').hidden = true;
  try {
    const response = await fetch('/api/login', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ token: input.value.trim() }), redirect: 'error',
      signal: AbortSignal.timeout(15000),
    });
    if (response.ok) {
      input.value = '';
      location.reload();
      return;
    }
    $('error').textContent = response.status === 429
      ? 'Too many attempts. Try again in ' + (response.headers.get('Retry-After') || 60) + ' seconds.'
      : response.status === 401
        ? 'That administrator key was not accepted. Check the key and try again.'
        : 'Sign-in failed. Check the dashboard address and try again.';
  } catch {
    $('error').textContent = 'Unable to reach the server. Check your connection and try again.';
  }
  $('error').hidden = false;
  input.value = '';
  input.focus();
  submit.disabled = false;
  submit.textContent = 'Sign in';
};
