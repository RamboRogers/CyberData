// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

// Shared by the add dialog and the in-place editor. Only non-default values
// are sent so an untouched profile follows the service defaults.
const groups = [
  {
    title: 'Requests',
    fields: [
      ['timeout_seconds', 'Request timeout (seconds)', 120, 5, 150],
      ['max_retries', 'Automatic retries', 4, 0, 4],
    ],
    hint: 'Set retries to 0 to skip delayed retries for this model. Eligible fallbacks still apply.',
  },
  {
    title: 'Output tokens',
    scope: 'summarizer',
    fields: [
      ['summary_tokens', 'File summary', 400, 64, 4096],
      ['curator_tokens', 'Folder recommendations', 3072, 128, 8192],
      ['pdf_tokens', 'PDF page', 3072, 128, 8192, 'vision'],
    ],
  },
  {
    title: 'Images and scanned PDFs',
    scope: 'vision',
    fields: [
      ['vision_concurrency', 'Simultaneous images per endpoint', 2, 1, 4],
      ['pdf_page_timeout_seconds', 'Automatic page timeout (seconds)', 60, 5, 120],
      ['pdf_document_timeout_seconds', 'Whole PDF timeout (seconds)', 150, 10, 150],
      ['interactive_timeout_seconds', 'Analyze page timeout (seconds)', 90, 5, 120],
    ],
    hint: 'Pages share the whole PDF timeout. Each call uses the shorter timeout.',
  },
];

export function limitFields(container, note) {
  container.innerHTML = groups.map(({ title, fields, hint, scope }, index) => `
    <fieldset data-scope="${scope || ''}">
      <legend>${title}${index === 0 ? '<button type="button" class="text-btn" data-reset-limits>Reset to defaults</button>' : ''}</legend>
      ${fields.map(([name, label, value, min, max, only]) => `
        <label data-scope="${only || ''}">
          <span>${label} <small>(${min}–${max})</small></span>
          <input type="number" name="${name}" min="${min}" max="${max}" value="${value}" step="1"
            inputmode="numeric" class="text-input mono" required>
        </label>`).join('')}
      ${hint ? `<p class="permission-hint">${hint}</p>` : ''}
    </fieldset>`).join('');

  const inputs = container.querySelectorAll('input');
  function values() {
    const overrides = {};
    for (const field of inputs) {
      if (!field.matches(':disabled') && field.valueAsNumber !== Number(field.defaultValue))
        overrides[field.name] = field.valueAsNumber;
    }
    return overrides;
  }

  function updateNote() {
    if (note) note.textContent = Object.keys(values()).length ? '· Custom limits' : '· Defaults';
  }

  function scope(role, vision) {
    for (const group of container.querySelectorAll('fieldset')) {
      const only = group.dataset.scope;
      const enabled = !only || (role === 'summarizer' && (only !== 'vision' || vision));
      group.classList.toggle('hidden', !enabled);
      group.disabled = !enabled;
    }
    for (const label of container.querySelectorAll('label[data-scope=vision]')) {
      label.classList.toggle('hidden', !vision);
      label.querySelector('input').disabled = !vision;
    }
    updateNote();
  }

  function load(overrides) {
    for (const field of inputs) field.value = overrides?.[field.name] ?? field.defaultValue;
    updateNote();
  }

  container.oninput = updateNote;
  container.querySelector('[data-reset-limits]').onclick = () => {
    load();
    container.dispatchEvent(new Event('input', { bubbles: true }));
  };
  // Reveal the failing input before the browser attempts to focus it.
  container.addEventListener('invalid', () => {
    const section = container.closest('details');
    if (section) section.open = true;
  }, true);
  return { load, scope, values };
}
