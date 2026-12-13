// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import { activeModels } from './models.js';

const $ = (id) => document.getElementById(id);

// Local viewing reuses indexed text. Manual analysis is independent of
// the automatic, permission-gated indexing pass.
function visionProfiles(st) {
  return activeModels(st).filter(
    (m) =>
      m.role === 'summarizer' &&
      m.approved &&
      Array.isArray(m.options?.modalities) &&
      m.options.modalities.some((v) => String(v).toLowerCase() === 'image')
  );
}

function destination(profile) {
  try {
    return profile.model_id + ' at ' + new URL(profile.endpoint).host;
  } catch {
    return profile.model_id;
  }
}

export function pdfTools({ state, api, toast, esc, refreshStatus, switchView }) {
  let popup,
    request,
    checking = false,
    repairing = false,
    previousStats;

  // Treat every model-provided field as untrusted text, including list items.
  function analysisHTML(data) {
    if (!data) return '';
    const text = (value) => (typeof value === 'string' ? esc(value.trim()) : '');
    const facts = Array.isArray(data.key_facts) ? data.key_facts.map(text).filter(Boolean) : [];
    const type = text(data.document_type);
    const summary = text(data.summary);
    const visuals = text(data.visuals);
    return [
      type && `<strong>${type}</strong>`,
      summary && `<p>${summary}</p>`,
      facts.length ? `<h4>Key facts</h4><ul>${facts.map((f) => `<li>${f}</li>`).join('')}</ul>` : '',
      visuals && `<h4>Visual interpretation</h4><p>${visuals}</p>`,
    ].join('');
  }

  function indexedInsights(pages) {
    if (!Array.isArray(pages)) return '';
    return pages
      .map((data) => {
        const html = analysisHTML(data);
        return html && Number.isInteger(data.page) && data.page > 0
          ? `<details class="pdf-insights"><summary>Page ${data.page} analysis</summary><div class="pdf-findings">${html}</div></details>`
          : '';
      })
      .join('');
  }

  function close() {
    request?.abort();
    request = null;
    if (popup) {
      popup.close();
      popup.remove();
      popup = null;
    }
    $('pdf-reader-tools').classList.add('hidden');
    $('pdf-reader-tools').replaceChildren();
  }

  function inspect(det) {
    close();
    if (det.file.file_family !== 'pdf') return;
    const el = $('pdf-reader-tools');
    el.classList.remove('hidden');
    if (!state.status?.pdf_reader_available) {
      el.textContent = 'Page rendering is unavailable. Read and Find use embedded text and existing transcripts.';
      return;
    }
    el.innerHTML = `<button id="pdf-open" type="button" class="btn btn-secondary btn-sm">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" aria-hidden="true">
        <path d="M4 2h10l5 5v6M14 2v6h5M4 2v20h7M8 11h5"/><circle cx="16" cy="17" r="4"/><path d="m19 20 3 3"/>
      </svg>View page</button>
      <span>Read and Find use embedded text and existing transcripts. Viewing a page keeps it local.</span>`;
    $('pdf-open').onclick = () => {
      const input = $('reader-start');
      if (!input || !input.reportValidity()) return;
      review(det, Number(input.value) || 1);
    };
  }

  function review(det, first) {
    const profiles = visionProfiles(state.status);
    const profile = profiles.find((m) => m.profile_rowid === det.vision_profile_rowid);
    const canSend = det.can_summarize && !!profile;
    let total = 0,
      page = first;
    const dialog = document.createElement('dialog');
    popup = dialog;
    dialog.id = 'pdf-review';
    dialog.setAttribute('aria-labelledby', 'pdf-file');
    dialog.innerHTML = `<header class="pdf-top">
      <h2 id="pdf-file">${esc(det.file.filename)}</h2>
      <button type="button" id="pdf-close" class="icon-btn" aria-label="Close page viewer" autofocus>
        <svg viewBox="0 0 24 24" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18"/></svg>
      </button></header>
      <div class="pdf-comparison">
        <section aria-label="Original page">
          <div class="pdf-nav">
            <button type="button" class="btn btn-secondary btn-sm" id="pdf-prev">Previous</button>
            <span id="pdf-position" aria-live="polite"></span>
            <button type="button" class="btn btn-secondary btn-sm" id="pdf-next">Next</button>
          </div>
          <div class="pdf-image-area">
            <button type="button" id="pdf-zoom" aria-label="Enlarge original page" aria-pressed="false"><img id="pdf-image" alt=""></button>
            <span id="pdf-loading" role="status"></span>
          </div>
          <button id="pdf-scale" type="button" class="text-btn hidden">Enlarge page</button>
        </section>
        <section aria-label="Vision model" class="pdf-transcription">
          <h2>Vision model</h2>
          <p id="pdf-disclosure"></p>
          <div class="row-actions">
            <button type="button" id="pdf-send" class="btn btn-primary btn-sm" disabled>Analyze page</button>
          </div>
          <div id="pdf-message" role="status"></div>
          <section id="pdf-insights" class="hidden">
            <div class="pdf-heading"><h3>Page analysis</h3>
              <button type="button" id="pdf-copy-analysis" class="text-btn">Copy analysis</button></div>
            <div id="pdf-analysis" class="pdf-findings" tabindex="0"></div>
          </section>
          <section id="pdf-transcript" class="hidden">
            <div class="pdf-heading"><h3>Transcription</h3>
              <button type="button" id="pdf-copy" class="text-btn">Copy text</button></div>
            <pre id="pdf-text" tabindex="0"></pre>
          </section>
        </section>
      </div>`;
    document.body.append(dialog);
    const zoom = $('pdf-zoom'),
      img = $('pdf-image'),
      send = $('pdf-send'),
      copy = $('pdf-copy'),
      copyAnalysis = $('pdf-copy-analysis');
    const msg = $('pdf-message'),
      out = $('pdf-text'),
      loading = $('pdf-loading'),
      analysis = $('pdf-analysis'),
      insights = $('pdf-insights'),
      transcript = $('pdf-transcript');
    const prev = $('pdf-prev'),
      next = $('pdf-next');
    const disclosure = $('pdf-disclosure');
    if (canSend) {
      disclosure.textContent = `Send this page to ${destination(profile)} for analysis and transcription. If the server rejects the image, CyberData may resend an adjusted JPEG once to the same server. The result stays out of the index.`;
    } else {
      send.classList.add('hidden');
      disclosure.textContent = det.names_only
        ? 'This folder is set to filenames only. You can still inspect the page locally.'
        : !profiles.length
          ? 'Choose a vision-capable summarizer in Models & System to analyze a page.'
          : 'Allow previews for a vision model in Folders, then reopen this PDF.';
    }
    const pageRequest = (signal, profileID = 0) =>
      api('/api/files/' + encodeURIComponent(det.file.file_id) + '/pdf-page', {
        method: 'POST',
        signal,
        body: JSON.stringify({ page, file_revision: det.file.file_revision, profile_rowid: profileID }),
      });
    function stop() {
      request?.abort();
      request = null;
      analysis.replaceChildren();
      out.textContent = '';
      insights.classList.add('hidden');
      transcript.classList.add('hidden');
      copyAnalysis.textContent = 'Copy analysis';
      copy.textContent = 'Copy text';
    }
    function setZoom(enlarge) {
      $('pdf-scale').textContent = enlarge ? 'Fit page' : 'Enlarge page';
      zoom.classList.toggle('enlarged', enlarge);
      zoom.setAttribute('aria-pressed', String(enlarge));
      zoom.setAttribute('aria-label', enlarge ? 'Fit original page' : 'Enlarge original page');
    }
    async function load(n) {
      stop();
      page = n;
      const job = new AbortController();
      request = job;
      msg.textContent = '';
      send.disabled = true;
      send.textContent = 'Analyze page';
      $('pdf-scale').classList.add('hidden');
      zoom.classList.add('hidden');
      setZoom(false);
      img.removeAttribute('src');
      loading.textContent = 'Rendering page locally…';
      prev.disabled = page <= 1;
      next.disabled = true;
      $('pdf-position').textContent = 'Page ' + page;
      try {
        const result = await pageRequest(job.signal);
        if (job !== request) return;
        total = result.total;
        $('pdf-position').textContent = `Page ${page} of ${total}`;
        img.alt = `Original PDF page ${page}`;
        img.src = 'data:image/jpeg;base64,' + result.image;
        await img.decode();
        if (job !== request) return;
        zoom.classList.remove('hidden');
        $('pdf-scale').classList.remove('hidden');
        loading.textContent = '';
        send.disabled = !canSend;
        send.textContent = 'Analyze page ' + page;
        next.disabled = page >= total;
      } catch (err) {
        if (job === request) loading.textContent = err.message;
      }
    }
    async function analyze() {
      if (!canSend || send.disabled) return;
      stop();
      const job = new AbortController();
      request = job;
      send.disabled = true;
      msg.textContent = 'Analyzing page ' + page + '…';
      try {
        const result = await pageRequest(job.signal, profile.profile_rowid);
        if (job !== request) return;
        analysis.innerHTML = analysisHTML(result.analysis);
        out.textContent = result.transcript || '';
        insights.classList.toggle('hidden', !analysis.textContent);
        transcript.classList.toggle('hidden', !out.textContent);
        msg.textContent =
          analysis.textContent || out.textContent
            ? 'AI-generated · Check details against the original.'
            : 'The model returned no usable details for this page.';
        send.textContent = 'Analyze again';
      } catch (err) {
        if (job === request) msg.textContent = err.message;
      } finally {
        if (job === request) send.disabled = false;
      }
    }
    send.onclick = analyze;
    async function copyResult(button, node) {
      const job = request;
      try {
        await navigator.clipboard.writeText(node.innerText);
        if (job === request) button.textContent = 'Copied';
      } catch {
        if (job !== request) return;
        msg.textContent = 'Select the text to copy it manually.';
        node.focus();
      }
    }
    copy.onclick = () => copyResult(copy, out);
    copyAnalysis.onclick = () => copyResult(copyAnalysis, analysis);
    prev.onclick = () => load(page - 1);
    next.onclick = () => load(page + 1);
    zoom.onclick = () => setZoom(!zoom.classList.contains('enlarged'));
    $('pdf-scale').onclick = zoom.onclick;
    $('pdf-close').onclick = () => dialog.close();
    dialog.onclose = () => {
      if (popup !== dialog) return;
      stop();
      popup = null;
      dialog.remove();
      $('pdf-open')?.focus({ preventScroll: true });
    };
    dialog.showModal();
    load(first);
  }

  async function status(st) {
    if (!['activity', 'system'].includes(state.view) || checking || repairing) return;
    checking = true;
    try {
      const data = await api('/api/pdf/status');
      const profiles = visionProfiles(st);
      const hasVision = profiles.length > 0;
      const offline =
        hasVision &&
        profiles.every((m) => st.model_health?.some((h) => h.profile_rowid === m.profile_rowid && h.status === 'offline'));
      const hash = JSON.stringify([
        data,
        st.pdf_reader_available,
        st.indexing_paused,
        st.active_summarizer?.profile_rowid,
        profiles.map((m) => m.profile_rowid),
        offline,
      ]);
      if (previousStats === hash) return;
      previousStats = hash;
      const label = !st.pdf_reader_available
        ? 'Text layer only'
        : !hasVision
          ? 'No vision model'
          : offline
            ? 'Vision model offline'
            : 'Vision analysis';
      const eligible = data.eligible && st.pdf_reader_available;
      const refreshable = data.vlm_eligible && st.pdf_reader_available && hasVision;
      const route = profiles.map((m) => esc(destination(m))).join(' → ');
      const hint = !st.pdf_reader_available
        ? 'Page rendering is unavailable. Check the CyberData service and reconnect.'
        : !hasVision
          ? 'Activate an image-capable summarizer, then allow selected previews in Folders.'
          : offline
            ? `Test ${route} before retrying. Existing transcripts remain searchable.`
            : `During indexing, CyberData tries permitted vision models in order (${route}). Read and Find use local text.`;
      const legacy = data.legacy_ocr
        ? `<p class="muted-text">Legacy OCR remains in ${data.legacy_ocr.toLocaleString()} PDF${data.legacy_ocr === 1 ? '' : 's'}.</p>`
        : '';
      $('pdf-health').innerHTML = `<section class="panel pdf-health-panel">
        <div class="panel-head"><h2>PDF extraction</h2><span class="muted-text">${label}</span></div>
        <p>Searchable text in ${data.with_text.toLocaleString()} of ${data.total.toLocaleString()} eligible PDFs · ${(data.vlm || 0).toLocaleString()} analyzed by a vision model${data.pending ? ' · ' + data.pending + ' in progress' : ''}</p>
        <p class="muted-text">${hint}</p>${legacy}
        ${eligible || refreshable ? '<button type="button" class="text-btn" id="pdf-activity">Review PDF jobs in Activity</button>' : ''}
      </section>`;
      if ($('pdf-activity')) $('pdf-activity').onclick = () => switchView('activity');
      const area = $('pdf-recovery');
      if (!eligible && !refreshable) {
        area.replaceChildren();
        return;
      }
      area.innerHTML =
        (refreshable
          ? `<div class="pdf-recovery-line">
        <div><strong>${data.vlm_eligible.toLocaleString()} PDF${data.vlm_eligible === 1 ? '' : 's'} ready for vision analysis</strong>
        <small>Replace missing or older text using the first available model permitted for each folder (${route}).</small></div>
        <button id="pdf-refresh-vlm" type="button" class="btn btn-secondary btn-sm">${st.indexing_paused ? 'Queue analysis' : 'Analyze scans'}</button>
      </div>`
          : '') +
        (eligible
          ? `<div class="pdf-recovery-line">
        <div><strong>${data.eligible.toLocaleString()} PDF preview${data.eligible === 1 ? '' : 's'} can be retried</strong>
        <small>Retry failed or empty previews. ${hasVision ? `Permitted page images may go to ${route}.` : 'Only embedded text is available without a vision model.'}</small></div>
        <button id="pdf-repair" type="button" class="btn btn-secondary btn-sm">${st.indexing_paused ? 'Queue for resume' : 'Retry PDFs'}</button>
      </div>`
          : '');
      const queue = async (transcribe) => {
        if (repairing) return;
        const buttons = area.querySelectorAll('button');
        buttons.forEach((b) => {
          b.disabled = true;
        });
        repairing = true;
        try {
          const result = await api(transcribe ? '/api/pdf/refresh-vlm' : '/api/pdf/repair', {
            method: 'POST',
            body: JSON.stringify(transcribe ? { profile_rowid: st.active_summarizer.profile_rowid } : {}),
          });
          toast(
            `${result.queued} PDF preview${result.queued === 1 ? '' : 's'} queued${st.indexing_paused ? ' for resume' : ''}`
          );
          area.replaceChildren();
          previousStats = null;
          repairing = false;
          await refreshStatus();
        } catch (err) {
          toast(err.message, 'err');
        } finally {
          repairing = false;
          buttons.forEach((b) => {
            b.disabled = false;
          });
        }
      };
      if (refreshable) $('pdf-refresh-vlm').onclick = () => queue(true);
      if (eligible) $('pdf-repair').onclick = () => queue(false);
    } catch {
      previousStats = null;
      $('pdf-health').textContent = 'PDF coverage unavailable. Reconnecting…';
      $('pdf-recovery').replaceChildren();
    } finally {
      checking = false;
    }
  }
  return { inspect, close, status, indexedInsights };
}
