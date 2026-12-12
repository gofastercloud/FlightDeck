/* BorderSquirrel Console — embedded vanilla PWA client. */
'use strict';

(() => {
  const HTTP_NOT_FOUND = 404;
  const HTTP_CONFLICT = 409;
  const HTTP_OK_MIN = 200;
  const HTTP_OK_MAX = 299;
  const SSE_RECONNECT_DELAY_MS = 3000;
  const CHAT_POLL_INTERVAL_MS = 2500;
  const CHAT_POLL_MAX_MS = 75000;
  const TOAST_DURATION_MS = 4000;
  const EXCERPT_PREVIEW_LINES = 4;
  const MAX_RESOLVED_HISTORY = 20;
  const UUID_BYTE_COUNT = 16;
  const HTTP_JSON_HEADER = 'application/json';

  const CHANNEL_REX_OSC = 'rex_osc';
  const KIND_AUTH = 'auth';
  const KIND_PERMISSION = 'permission';
  const CRITIC_WATCHDOG_RE = /\b(critic|watchdog|circuit[-_ ]?breaker|3[-_ ]?strike|mq_conflict)\b/i;
  const OPTION_LINE_RE = /^\s*([1-9])[.)]\s+(.+)$/;

  const state = {
    activeTab: 'inbox',
    detailMode: 'browse',
    approvals: [],
    approvalsRevision: 0,
    expandedApprovals: new Set(),
    optimisticPending: new Set(),
    highlightedApprovalId: null,
    fleet: { sessions: [], projects: [], unreachable_hosts: [] },
    fleetCollapsedProjects: new Set(),
    fleetCollapsedSessions: new Set(),
    fleetExpandedAgents: new Set(),
    mqBySession: new Map(),
    selectedHost: '',
    selectedSession: '',
    docs: [],
    docsRequestSeq: 0,
    activeDoc: null,
    browseCollapsedFolders: new Set(),
    chatMessages: [],
    seenChatIds: new Set(),
    optimisticChatById: new Map(),
    sseConnected: false,
    swReg: null,
    vapidKeyBytes: null,
    pushSubscribed: false,
    statsScope: 'repo',
    statsSince: '7d',
    statsProject: '',
    fleetProjects: [],
    statsReport: null,
    statsLoading: false,
    statsError: null,
    summaryReport: null,
    summaryLoading: false,
    summaryError: null,
    summaryFormat: 'markdown',
    summaryProject: '',
    summaryLimit: 10,
    lastNonStatsTab: 'inbox',
    govRepo: '',
    govType: '',
    govStatus: '',
    govInferredOnly: false,
    govInventory: null,
    govActiveDoc: null,
    govLoading: false,
    govError: null,
  };

  const dom = {};

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) {
      node.className = className;
    }
    if (text !== undefined && text !== null) {
      node.textContent = String(text);
    }
    return node;
  }

  function createSvgIcon(paths, size = 18, className = 'icon-svg') {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('width', String(size));
    svg.setAttribute('height', String(size));
    svg.setAttribute('fill', 'none');
    svg.setAttribute('stroke', 'currentColor');
    svg.setAttribute('stroke-width', '2');
    svg.setAttribute('stroke-linecap', 'round');
    svg.setAttribute('stroke-linejoin', 'round');
    svg.setAttribute('aria-hidden', 'true');
    if (className) {
      svg.setAttribute('class', className);
    }
    for (const d of paths) {
      const p = document.createElementNS(ns, 'path');
      p.setAttribute('d', d);
      svg.appendChild(p);
    }
    return svg;
  }

  function createFaceIDIcon() {
    return createSvgIcon([
      'M7 3H5a2 2 0 0 0-2 2v2',
      'M17 3h2a2 2 0 0 1 2 2v2',
      'M3 17v2a2 2 0 0 0 2 2h2',
      'M17 21h2a2 2 0 0 0 2-2v-2',
      'M9 9v1',
      'M15 9v1',
      'M12 9v3.5a1 1 0 0 1-1 1',
      'M9 16a4 4 0 0 0 6 0',
    ], 17);
  }

  function createCheckCircleIcon() {
    return createSvgIcon([
      'M22 11.08V12a10 10 0 1 1-5.93-9.14',
      'M22 4 12 14.01l-3-3',
    ], 24, 'icon-svg empty-state-icon');
  }

  function clearNode(node) {
    while (node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function showToast(message, isError = false) {
    const toast = el('div', isError ? 'toast toast-error' : 'toast', message);
    dom.toastRegion.appendChild(toast);
    window.setTimeout(() => {
      if (toast.parentNode) {
        toast.parentNode.removeChild(toast);
      }
    }, TOAST_DURATION_MS);
  }

  function generateMsgID() {
    if (window.crypto && typeof window.crypto.randomUUID === 'function') {
      return window.crypto.randomUUID();
    }
    const bytes = new Uint8Array(UUID_BYTE_COUNT);
    window.crypto.getRandomValues(bytes);
    bytes[6] = (bytes[6] & 0x0f) | 0x40;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
  }

  function base64UrlToUint8Array(base64Url) {
    const padLen = (4 - (base64Url.length % 4)) % 4;
    const base64 = (base64Url + '='.repeat(padLen)).replace(/-/g, '+').replace(/_/g, '/');
    const raw = window.atob(base64);
    const out = new Uint8Array(raw.length);
    for (let i = 0; i < raw.length; i += 1) {
      out[i] = raw.charCodeAt(i);
    }
    return out;
  }

  function arrayBufferToBase64Url(buf) {
    const bytes = new Uint8Array(buf);
    let bin = '';
    for (let i = 0; i < bytes.length; i += 1) {
      bin += String.fromCharCode(bytes[i]);
    }
    return window.btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }

  function isStandalonePWA() {
    return (window.matchMedia && window.matchMedia('(display-mode: standalone)').matches)
      || window.navigator.standalone === true;
  }

  function isSafariBrowser() {
    const ua = window.navigator.userAgent || '';
    return /Safari/i.test(ua) && !/Chrome|CriOS|FxiOS|Edg|EdgiOS|OPR|Android/i.test(ua);
  }

  function formatTime(isoStr) {
    if (!isoStr) {
      return '';
    }
    const d = new Date(isoStr);
    if (Number.isNaN(d.getTime())) {
      return '';
    }
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  async function apiGet(path) {
    const resp = await fetch(path, { headers: { Accept: HTTP_JSON_HEADER } });
    if (!resp.ok) {
      const err = new Error(`HTTP ${resp.status}`);
      err.status = resp.status;
      throw err;
    }
    return resp.json();
  }

  async function apiPost(path, body) {
    const resp = await fetch(path, {
      method: 'POST',
      headers: {
        'Content-Type': HTTP_JSON_HEADER,
        Accept: HTTP_JSON_HEADER,
      },
      body: JSON.stringify(body),
    });
    let data = null;
    try {
      data = await resp.json();
    } catch (_err) {
      data = null;
    }
    if (resp.status < HTTP_OK_MIN || resp.status > HTTP_OK_MAX) {
      const msg = (data && data.error) ? data.error : `HTTP ${resp.status}`;
      const err = new Error(msg);
      err.status = resp.status;
      err.data = data;
      throw err;
    }
    return data;
  }

  function requiresBiometricForItem(item, action) {
    const mode = state.biometricMode || 'off';
    if (mode === 'off') return false;
    if (mode === 'approvals') return true;
    if (mode === 'destructive') {
      const kind = item ? item.kind : '';
      return (action === 'approve' || action === 'choice') &&
        (kind === 'escalation' || kind === 'auth' || kind === 'permission');
    }
    return false;
  }

  async function obtainBiometricAssertion(id, item, action, expectedHeadSHA) {
    if (!window.PublicKeyCredential || !navigator.credentials) {
      throw new Error('WebAuthn is not supported in this browser');
    }
    let ch = (item && item.biometric && item.biometric.required && action === 'approve')
      ? item.biometric
      : null;
    if (!ch) {
      ch = await apiPost('./api/v1/webauthn/challenge', {
        approval_id: id,
        action,
        head_sha: expectedHeadSHA || (item && item.head_sha) || '',
      });
      if (!ch || !ch.required) return null;
    }
    const allowCredentials = (ch.credential_ids || []).map((cid) => ({
      type: 'public-key',
      id: base64UrlToUint8Array(cid),
    }));
    const cred = await navigator.credentials.get({
      publicKey: {
        challenge: base64UrlToUint8Array(ch.challenge),
        rpId: ch.rp_id,
        userVerification: 'required',
        timeout: 60000,
        allowCredentials,
      },
    });
    return {
      credential_id: arrayBufferToBase64Url(cred.rawId),
      client_data_json_b64: arrayBufferToBase64Url(cred.response.clientDataJSON),
      auth_data_b64: arrayBufferToBase64Url(cred.response.authenticatorData),
      signature_b64: arrayBufferToBase64Url(cred.response.signature),
      nonce: ch.nonce,
    };
  }

  // Single resolution entry point wrapped with 0-RTT WebAuthn step-up when required.
  async function resolveApproval(id, body) {
    const item = state.approvals.find((a) => a.id === id);
    if (requiresBiometricForItem(item, body.action)) {
      try {
        const assertion = await obtainBiometricAssertion(id, item, body.action, body.expected_head_sha);
        if (assertion) {
          body = Object.assign({}, body, { webauthn: assertion });
        }
      } catch (err) {
        showToast(`Biometric verification failed: ${err.message}`, true);
        return null;
      }
    }
    const snapshot = item ? Object.assign({}, item) : null;

    state.optimisticPending.add(id);
    if (item) {
      item.resolved_at = new Date().toISOString();
      item.resolved_via = 'web';
      item.resolution = body.action;
    }
    renderInbox();

    try {
      const updated = await apiPost(`./api/v1/approvals/${encodeURIComponent(id)}/resolve`, body);
      state.optimisticPending.delete(id);
      upsertApproval(updated);
      renderInbox();
      showToast(`Resolved (${body.action})`);
      return updated;
    } catch (err) {
      state.optimisticPending.delete(id);
      if (snapshot) {
        upsertApproval(snapshot);
      }
      if (err && (err.status === HTTP_CONFLICT || err.status === HTTP_NOT_FOUND)) {
        const msg = err.status === HTTP_NOT_FOUND
          ? 'Approval no longer exists — refreshed'
          : 'Approval changed or superseded — refreshed';
        showToast(msg, true);
        await fetchApprovals();
      } else {
        renderInbox();
        showToast(`Resolve failed: ${err && err.message ? err.message : 'network error'}`, true);
      }
      return null;
    }
  }

  function approvalPriorityTier(ap) {
    if (ap.channel === CHANNEL_REX_OSC) {
      return 0;
    }
    const haystack = `${ap.title || ''} ${ap.summary || ''} ${ap.id || ''}`;
    if (CRITIC_WATCHDOG_RE.test(haystack)) {
      return 2;
    }
    return 1;
  }

  function approvalCategoryLabel(ap) {
    if (ap.kind === KIND_AUTH) {
      return { text: 'Auth Handoff', cls: 'pill pill-warn' };
    }
    if (ap.channel === CHANNEL_REX_OSC) {
      return { text: `Rex ${ap.kind || 'blocked'}`, cls: 'pill pill-danger' };
    }
    const tier = approvalPriorityTier(ap);
    if (tier === 2) {
      return { text: 'Critic / Watchdog', cls: 'pill pill-warn' };
    }
    return { text: 'CTO Escalation', cls: 'pill pill-accent' };
  }

  function parseNumberedOptions(excerpt) {
    if (!excerpt) {
      return [];
    }
    const options = [];
    const seen = new Set();
    const lines = excerpt.split('\n');
    for (const line of lines) {
      const m = OPTION_LINE_RE.exec(line);
      if (m && !seen.has(m[1])) {
        seen.add(m[1]);
        options.push({ num: m[1], label: m[2].trim() });
      }
    }
    return options;
  }

  function upsertApproval(ap) {
    if (!ap || !ap.id) {
      return;
    }
    if (typeof ap.revision === 'number' && ap.revision > 0) {
      if (ap.revision < state.approvalsRevision) {
        return;
      }
      state.approvalsRevision = ap.revision;
    }
    const idx = state.approvals.findIndex((a) => a.id === ap.id);
    if (idx >= 0) {
      state.approvals[idx] = ap;
    } else {
      state.approvals.unshift(ap);
    }
  }

  function applyApprovalsSnapshot(data) {
    if (!data) {
      return;
    }
    const rev = typeof data.revision === 'number' ? data.revision : 0;
    if (rev > 0 && rev < state.approvalsRevision) {
      return;
    }
    if (rev > state.approvalsRevision) {
      state.approvalsRevision = rev;
    }
    state.approvals = Array.isArray(data.approvals) ? data.approvals : [];
    renderInbox();
  }

  function updateAppBadge(pendingCount) {
    if (window.navigator && typeof window.navigator.setAppBadge === 'function') {
      if (pendingCount > 0) {
        window.navigator.setAppBadge(pendingCount).catch(() => {});
      } else if (typeof window.navigator.clearAppBadge === 'function') {
        window.navigator.clearAppBadge().catch(() => {});
      }
    }
    if (window.navigator && navigator.serviceWorker && navigator.serviceWorker.controller) {
      navigator.serviceWorker.controller.postMessage({
        type: 'bsq.badge',
        count: pendingCount,
      });
    }
  }

  function renderInbox() {
    const pending = [];
    const resolved = [];

    for (const ap of state.approvals) {
      if (ap.resolved_at) {
        resolved.push(ap);
      } else {
        pending.push(ap);
      }
    }

    pending.sort((a, b) => {
      const tierDiff = approvalPriorityTier(a) - approvalPriorityTier(b);
      if (tierDiff !== 0) {
        return tierDiff;
      }
      return new Date(b.opened_at || 0).getTime() - new Date(a.opened_at || 0).getTime();
    });

    resolved.sort((a, b) => new Date(b.resolved_at || 0).getTime() - new Date(a.resolved_at || 0).getTime());
    const recentResolved = resolved.slice(0, MAX_RESOLVED_HISTORY);

    dom.inboxCount.textContent = String(pending.length);
    if (pending.length > 0) {
      dom.navInboxBadge.textContent = String(pending.length);
      dom.navInboxBadge.hidden = false;
    } else {
      dom.navInboxBadge.hidden = true;
    }
    updateAppBadge(pending.length);

    clearNode(dom.inboxPending);
    if (pending.length === 0) {
      const empty = el('div', 'empty-state');
      empty.appendChild(createCheckCircleIcon());
      empty.appendChild(el('span', null, 'All clear — no pending approvals.'));
      dom.inboxPending.appendChild(empty);
    } else {
      for (const ap of pending) {
        dom.inboxPending.appendChild(renderApprovalCard(ap, false));
      }
    }

    dom.historyCount.textContent = String(recentResolved.length);
    dom.inboxHistoryWrap.hidden = recentResolved.length === 0;
    clearNode(dom.inboxHistory);
    for (const ap of recentResolved) {
      dom.inboxHistory.appendChild(renderApprovalCard(ap, true));
    }
    scrollToHighlightedApproval();
  }

  // Deep-link landing is view-only: scroll to and highlight the card. Approval
  // always needs an explicit tap on the Approve button.
  function scrollToHighlightedApproval() {
    if (!state.highlightedApprovalId || state.deepLinkScrolled === state.highlightedApprovalId) {
      return;
    }
    const card = dom.inboxPending.querySelector('[data-approval-id="' + CSS.escape(state.highlightedApprovalId) + '"]');
    if (card && typeof card.scrollIntoView === 'function') {
      state.deepLinkScrolled = state.highlightedApprovalId;
      card.scrollIntoView({ block: 'center', behavior: 'smooth' });
    }
  }

  function approvalUrgencyClass(ap, isResolved) {
    if (isResolved) return '';
    if (ap.channel === CHANNEL_REX_OSC) return 'card-urgency-danger';
    if (ap.kind === KIND_AUTH || approvalPriorityTier(ap) === 2) return 'card-urgency-warn';
    return 'card-urgency-accent';
  }

  function approvalRiskPill(riskClass) {
    const r = String(riskClass || '').toLowerCase();
    switch (r) {
      case 'critical': return { cls: 'pill pill-danger approval-risk-pill', text: 'CRITICAL' };
      case 'high': return { cls: 'pill pill-danger approval-risk-pill', text: 'HIGH RISK' };
      case 'medium': return { cls: 'pill pill-warn approval-risk-pill', text: 'MEDIUM' };
      case 'low': return { cls: 'pill pill-subtle approval-risk-pill', text: 'LOW' };
      default: return null;
    }
  }

  function renderApprovalCard(ap, isResolved) {
    const isHighlighted = state.highlightedApprovalId === ap.id;
    const urgencyCls = approvalUrgencyClass(ap, isResolved);
    const cardClasses = ['card', 'approval-card', urgencyCls, isHighlighted ? 'is-highlighted' : ''].filter(Boolean).join(' ');
    const card = el('article', cardClasses);
    card.dataset.approvalId = ap.id;

    const top = el('div', 'card-top');
    const meta = el('div', 'card-meta');
    const cat = approvalCategoryLabel(ap);
    meta.appendChild(el('span', cat.cls, cat.text));
    const riskPill = approvalRiskPill(ap.risk_class);
    if (riskPill) {
      meta.appendChild(el('span', riskPill.cls, riskPill.text));
    }
    meta.appendChild(el('span', null, `${ap.host || 'local'} / ${ap.session || '-'}`));
    if (ap.block_id) {
      meta.appendChild(el('span', 'pill pill-subtle', ap.block_id));
    }
    if (ap.head_sha) {
      meta.appendChild(el('span', 'pill pill-subtle', ap.head_sha.slice(0, 7)));
    }
    top.appendChild(meta);
    top.appendChild(el('span', 'card-time', formatTime(isResolved ? ap.resolved_at : ap.opened_at)));
    card.appendChild(top);

    const intentBox = el('div', 'approval-intent');
    const actionText = ap.action || ap.title || ap.id;
    intentBox.appendChild(el('h2', 'card-title approval-action', actionText));

    const targetText = ap.target || `${ap.host || 'local'} / ${ap.session || '-'}`;
    const triggerText = ap.trigger || ap.summary || '';
    const intentRows = el('div', 'approval-intent-rows');
    if (targetText) {
      const row = el('div', 'approval-intent-row');
      row.appendChild(el('span', 'approval-intent-label', 'Target'));
      row.appendChild(el('span', 'approval-intent-value', targetText));
      intentRows.appendChild(row);
    }
    if (triggerText) {
      const row = el('div', 'approval-intent-row');
      row.appendChild(el('span', 'approval-intent-label', 'Trigger'));
      row.appendChild(el('span', 'approval-intent-value', triggerText));
      intentRows.appendChild(row);
    }
    if (intentRows.childNodes.length > 0) {
      intentBox.appendChild(intentRows);
    }
    card.appendChild(intentBox);

    const rawText = ap.raw_context || ap.excerpt || (ap.summary && ap.summary !== triggerText ? ap.summary : '');
    if (rawText) {
      const details = document.createElement('details');
      details.className = 'approval-raw-details';
      const summaryEl = document.createElement('summary');
      summaryEl.textContent = 'Show raw details';
      details.appendChild(summaryEl);
      details.appendChild(el('pre', 'excerpt-box', rawText));
      card.appendChild(details);
    }

    if (isResolved) {
      const resMeta = el('div', 'card-meta');
      resMeta.appendChild(el('span', 'pill pill-live', `Resolved via ${ap.resolved_via || 'web'}`));
      if (ap.resolution) {
        resMeta.appendChild(el('span', null, ap.resolution));
      }
      if (ap.resolved_by) {
        resMeta.appendChild(el('span', null, `by ${ap.resolved_by}`));
      }
      card.appendChild(resMeta);
      return card;
    }

    if (ap.kind === KIND_AUTH) {
      const cmd = `rex attach -s ${ap.session}`;
      const handoff = el('div', 'handoff-box');
      handoff.appendChild(el('span', null, cmd));
      const copyBtn = el('button', 'btn btn-sm', 'Copy');
      copyBtn.type = 'button';
      copyBtn.addEventListener('click', () => {
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(cmd).then(() => showToast('Copied command')).catch(() => {});
        }
      });
      handoff.appendChild(copyBtn);
      card.appendChild(handoff);
      return card;
    }

    const actions = el('div', 'card-actions');
    const busy = state.optimisticPending.has(ap.id);
    const expectedHead = ap.head_sha || '';
    const biometricActive = requiresBiometricForItem(ap, 'approve');

    const approveBtn = el('button', 'btn btn-approve btn-approve-primary');
    approveBtn.type = 'button';
    approveBtn.disabled = busy;
    if (biometricActive) {
      approveBtn.appendChild(createFaceIDIcon());
      approveBtn.appendChild(document.createTextNode('Approve with Face ID'));
    } else {
      approveBtn.textContent = 'Approve';
    }
    approveBtn.addEventListener('click', () => {
      resolveApproval(ap.id, { action: 'approve', expected_head_sha: expectedHead });
    });
    actions.appendChild(approveBtn);

    if (ap.kind === KIND_PERMISSION) {
      const options = parseNumberedOptions(ap.excerpt);
      for (const opt of options) {
        const optBtn = el('button', 'btn btn-sm', `${opt.num}: ${opt.label.slice(0, 22)}`);
        optBtn.type = 'button';
        optBtn.disabled = busy;
        optBtn.addEventListener('click', () => {
          resolveApproval(ap.id, {
            action: 'choice',
            choice: opt.num,
            expected_head_sha: expectedHead,
          });
        });
        actions.appendChild(optBtn);
      }
    }

    const replyBox = el('form', 'reply-box');
    replyBox.hidden = true;
    const replyInput = el('input', 'input');
    replyInput.type = 'text';
    replyInput.placeholder = 'Reply or rejection reason...';
    const replySubmit = el('button', 'btn btn-primary btn-sm', 'Send');
    replySubmit.type = 'submit';
    replyBox.appendChild(replyInput);
    replyBox.appendChild(replySubmit);

    let pendingMode = 'text';

    const rejectBtn = el('button', 'btn btn-deny card-actions-secondary', 'Reject…');
    rejectBtn.type = 'button';
    rejectBtn.disabled = busy;
    rejectBtn.addEventListener('click', () => {
      pendingMode = 'deny';
      replyInput.placeholder = 'Reason for rejection (optional)...';
      replySubmit.textContent = 'Confirm Reject';
      replyBox.hidden = false;
      replyInput.focus();
    });
    actions.appendChild(rejectBtn);

    const replyBtn = el('button', 'btn btn-ghost card-actions-secondary', 'Reply…');
    replyBtn.type = 'button';
    replyBtn.disabled = busy;
    replyBtn.addEventListener('click', () => {
      pendingMode = 'text';
      replyInput.placeholder = 'Reply text...';
      replySubmit.textContent = 'Send Reply';
      replyBox.hidden = false;
      replyInput.focus();
    });
    actions.appendChild(replyBtn);

    replyBox.addEventListener('submit', (ev) => {
      ev.preventDefault();
      const text = replyInput.value.trim();
      if (pendingMode === 'text' && !text) {
        return;
      }
      resolveApproval(ap.id, {
        action: pendingMode,
        text,
        expected_head_sha: expectedHead,
      });
    });

    card.appendChild(actions);
    card.appendChild(replyBox);
    return card;
  }

  function sessionStateBadgeClass(sessionState) {
    switch (sessionState) {
      case 'stalled':
        return 'pill pill-danger pill-stalled';
      case 'approval_needed':
      case 'error':
      case 'blocked':
        return 'pill pill-danger';
      case 'working':
      case 'bg-cmd':
        return 'pill pill-accent';
      case 'waiting':
        return 'pill pill-warn';
      default:
        return 'pill pill-muted';
    }
  }

  function countSessionStalled(s) {
    if (!s) return 0;
    if (Array.isArray(s.stalled_workers)) {
      return s.stalled_workers.length;
    }
    if (typeof s.stalled_workers === 'number' && s.stalled_workers > 0) {
      return s.stalled_workers;
    }
    if (typeof s.stalled_count === 'number' && s.stalled_count > 0) {
      return s.stalled_count;
    }
    const list = Array.isArray(s.workers) ? s.workers : (Array.isArray(s.agents) ? s.agents : null);
    if (list) {
      return list.filter((w) => w && (w.state === 'stalled' || w.stalled)).length;
    }
    return 0;
  }

  function normalizeFleetProjects(fleet) {
    if (fleet && Array.isArray(fleet.projects) && fleet.projects.length > 0) {
      return fleet.projects;
    }
    const sessions = (fleet && Array.isArray(fleet.sessions)) ? fleet.sessions : [];
    if (sessions.length === 0) return [];
    const byProj = new Map();
    for (const s of sessions) {
      const proj = (s && s.project) ? s.project : 'Standalone';
      if (!byProj.has(proj)) byProj.set(proj, []);
      byProj.get(proj).push(s);
    }
    const out = [];
    for (const [project, list] of byProj.entries()) {
      let pmSession = '';
      let active = 0;
      let waiting = 0;
      let total = 0;
      let worstState = 'idle';
      const rank = (st) => {
        switch (st) {
          case 'approval_needed': return 6;
          case 'error':
          case 'blocked': return 5;
          case 'stalled': return 4;
          case 'working':
          case 'bg-cmd': return 3;
          case 'waiting': return 2;
          default: return 1;
        }
      };
      for (const s of list) {
        if (!pmSession && (s.role === 'pm' || (s.session && s.session.startsWith('BS-PM-')))) {
          pmSession = s.session;
        }
        active += Number(s.active_workers) || 0;
        waiting += Number(s.waiting_workers) || 0;
        total += Number(s.total_workers) || 0;
        const st = s.stalled && s.state !== 'stalled' ? 'stalled' : (s.state || 'idle');
        if (rank(st) > rank(worstState)) worstState = st;
      }
      out.push({
        project,
        pm_session: pmSession,
        state: worstState,
        session_count: list.length,
        active_workers: active,
        waiting_workers: waiting,
        total_workers: total,
        sessions: list,
      });
    }
    return out;
  }

  function renderFleetSessionCard(s) {
    const stalledCount = countSessionStalled(s);
    const isStalled = s.state === 'stalled' || Boolean(s.stalled) || stalledCount > 0;
    const sessKey = `${s.host || 'local'}:${s.session}`;
    const details = el('details', isStalled ? 'card session-card fleet-session-node session-card-stalled' : 'card session-card fleet-session-node');
    if (!state.fleetCollapsedSessions.has(sessKey)) {
      details.open = true;
    }
    details.addEventListener('toggle', () => {
      if (details.open) {
        state.fleetCollapsedSessions.delete(sessKey);
      } else {
        state.fleetCollapsedSessions.add(sessKey);
      }
    });

    const summary = el('summary', 'fleet-session-summary');
    const titleWrap = el('div', 'card-meta');
    titleWrap.appendChild(el('span', 'session-name', s.session));
    if (s.host && s.host !== 'local') {
      titleWrap.appendChild(el('span', 'pill pill-muted', s.host));
    }
    titleWrap.appendChild(renderRolePill(s.role_badge, s.role, s.session));
    summary.appendChild(titleWrap);

    const badgesWrap = el('div', 'fleet-summary-badges');
    const stateLabel = s.state === 'stalled' ? 'STALLED' : (s.state || 'idle');
    badgesWrap.appendChild(el('span', sessionStateBadgeClass(s.state), stateLabel));
    if (isStalled && s.state !== 'stalled') {
      const badgeText = stalledCount > 0 ? `STALLED (${stalledCount})` : 'STALLED';
      badgesWrap.appendChild(el('span', 'pill pill-danger pill-stalled', badgeText));
    }
    summary.appendChild(badgesWrap);
    details.appendChild(summary);

    const body = el('div', 'fleet-session-body');
    const stats = el('div', 'session-stats');
    stats.appendChild(el('span', 'stat-pill', `Workers: ${s.active_workers || 0} active / ${s.waiting_workers || 0} wait (${s.total_workers || 0})`));
    if (stalledCount > 0) {
      stats.appendChild(el('span', 'stat-pill stat-pill-stalled', `Stalled: ${stalledCount}`));
    }
    const prText = (typeof s.open_prs === 'number' && s.open_prs >= 0) ? String(s.open_prs) : '—';
    stats.appendChild(el('span', 'stat-pill', `PRs: ${prText}`));
    if (s.tests_status) {
      const testLabel = s.tests_detail ? `${s.tests_status} (${s.tests_detail})` : s.tests_status;
      stats.appendChild(el('span', 'stat-pill', `Tests: ${testLabel}`));
    }
    if (typeof s.context_pct === 'number' && s.context_pct >= 0) {
      const ctxPill = el('span', 'stat-pill metric-bar');
      ctxPill.appendChild(document.createTextNode(`Ctx ${Math.round(s.context_pct)}%`));
      const prog = el('progress', 'metric-progress');
      prog.max = 100;
      prog.value = Math.min(100, Math.max(0, s.context_pct));
      ctxPill.appendChild(prog);
      stats.appendChild(ctxPill);
    }
    if (typeof s.cache_hit_pct === 'number' && s.cache_hit_pct >= 0) {
      const cachePill = el('span', 'stat-pill metric-bar');
      cachePill.appendChild(document.createTextNode(`Cache ${Math.round(s.cache_hit_pct)}%`));
      const prog = el('progress', 'metric-progress');
      prog.max = 100;
      prog.value = Math.min(100, Math.max(0, s.cache_hit_pct));
      cachePill.appendChild(prog);
      stats.appendChild(cachePill);
    }
    body.appendChild(stats);

    if (s.escalation || s.latest_status) {
      body.appendChild(el('p', 'card-summary', s.escalation || s.latest_status));
    }

    const agents = Array.isArray(s.agents) ? s.agents : (Array.isArray(s.workers) ? s.workers : []);
    if (agents.length > 0 || (s.total_workers || 0) > 0) {
      const agentsWrap = el('details', 'fleet-agents-group');
      if (state.fleetExpandedAgents.has(sessKey)) {
        agentsWrap.open = true;
      }
      agentsWrap.addEventListener('toggle', () => {
        if (agentsWrap.open) {
          state.fleetExpandedAgents.add(sessKey);
        } else {
          state.fleetExpandedAgents.delete(sessKey);
        }
      });
      const agentCount = agents.length > 0 ? agents.length : (s.total_workers || 0);
      const agentsSummary = el('summary', 'fleet-agents-summary');
      agentsSummary.appendChild(el('span', null, `Agents (${agentCount})`));
      agentsWrap.appendChild(agentsSummary);

      const agentsList = el('div', 'fleet-agents-list');
      if (agents.length === 0) {
        agentsList.appendChild(el('div', 'fleet-agent-empty', `${s.active_workers || 0} active, ${s.waiting_workers || 0} waiting`));
      } else {
        for (const ag of agents) {
          const row = el('div', ag.stalled ? 'fleet-agent-row fleet-agent-stalled' : 'fleet-agent-row');
          const left = el('div', 'fleet-agent-main');
          const nameClass = (ag.role_badge && ag.role_badge.bold) ? 'fleet-agent-name role-bold' : 'fleet-agent-name';
          left.appendChild(el('span', nameClass, ag.name || ag.id || 'agent'));
          left.appendChild(renderRolePill(ag.role_badge, ag.role, ag.name || ag.id));
          if (ag.model) {
            left.appendChild(el('span', 'fleet-agent-model', ag.model));
          }
          row.appendChild(left);

          const right = el('div', 'fleet-agent-meta');
          if (typeof ag.context_pct === 'number' && ag.context_pct > 0) {
            right.appendChild(el('span', 'fleet-agent-ctx', `Ctx ${Math.round(ag.context_pct)}%`));
          }
          right.appendChild(el('span', sessionStateBadgeClass(ag.state), ag.state || 'idle'));
          row.appendChild(right);

          const detailText = ag.last_action || ag.task;
          if (detailText) {
            row.appendChild(el('div', 'fleet-agent-task', detailText));
          }
          agentsList.appendChild(row);
        }
      }
      agentsWrap.appendChild(agentsList);
      body.appendChild(agentsWrap);
    }

    const openChat = () => {
      selectSession(s.host || 'local', s.session);
      setActiveTab('chat');
    };
    const actions = el('div', 'card-actions');
    const browseBtn = el('button', 'btn btn-ghost btn-sm card-actions-secondary', 'Browse Docs');
    browseBtn.type = 'button';
    browseBtn.addEventListener('click', (ev) => {
      ev.stopPropagation();
      selectSession(s.host || 'local', s.session);
      setActiveTab('browse');
    });
    const chatBtn = el('button', 'btn btn-ghost btn-sm card-actions-secondary', 'Open Chat');
    chatBtn.type = 'button';
    chatBtn.addEventListener('click', (ev) => {
      ev.stopPropagation();
      openChat();
    });
    actions.appendChild(browseBtn);
    actions.appendChild(chatBtn);
    body.appendChild(actions);

    details.appendChild(body);
    return details;
  }

  function renderFleet() {
    renderMergeQueueStrip();

    const projects = normalizeFleetProjects(state.fleet);
    const unreachable = (state.fleet && Array.isArray(state.fleet.unreachable_hosts)) ? state.fleet.unreachable_hosts : [];

    clearNode(dom.fleetHosts);
    if (projects.length === 0 && unreachable.length === 0) {
      dom.fleetHosts.appendChild(el('div', 'empty-state', 'No active BorderSquirrel sessions discovered.'));
      return;
    }

    for (const proj of projects) {
      const projDetails = el('details', 'host-group fleet-project-group');
      if (!state.fleetCollapsedProjects.has(proj.project)) {
        projDetails.open = true;
      }
      projDetails.addEventListener('toggle', () => {
        if (projDetails.open) {
          state.fleetCollapsedProjects.delete(proj.project);
        } else {
          state.fleetCollapsedProjects.add(proj.project);
        }
      });

      const hdr = el('summary', 'host-header fleet-project-header');
      const left = el('div', 'fleet-project-title');
      left.appendChild(el('span', 'fleet-project-name', proj.project));
      if (proj.pm_session) {
        left.appendChild(el('span', 'pill pill-subtle', `PM: ${proj.pm_session}`));
      }
      left.appendChild(el('span', 'fleet-project-counts', `${proj.session_count || proj.sessions.length} sess · ${proj.active_workers || 0}/${proj.total_workers || 0} workers`));
      hdr.appendChild(left);
      hdr.appendChild(el('span', sessionStateBadgeClass(proj.state), proj.state || 'idle'));
      projDetails.appendChild(hdr);

      const sessionsWrap = el('div', 'fleet-project-sessions');
      for (const s of (proj.sessions || [])) {
        sessionsWrap.appendChild(renderFleetSessionCard(s));
      }
      projDetails.appendChild(sessionsWrap);
      dom.fleetHosts.appendChild(projDetails);
    }

    for (const u of unreachable) {
      const group = el('section', 'host-group fleet-offline-host');
      const hdr = el('div', 'host-header');
      hdr.appendChild(el('span', null, u.host || 'remote'));
      hdr.appendChild(el('span', 'pill pill-danger', 'OFFLINE'));
      group.appendChild(hdr);
      group.appendChild(el('div', 'card-summary', u.error || 'unreachable'));
      dom.fleetHosts.appendChild(group);
    }
  }

  function renderMergeQueueStrip() {
    clearNode(dom.mqStrip);
    if (state.mqBySession.size === 0) {
      dom.mqStrip.hidden = true;
      return;
    }
    dom.mqStrip.hidden = false;
    dom.mqStrip.appendChild(el('strong', 'card-meta', 'Merge Queue'));
    for (const [sessionKey, mq] of state.mqBySession.entries()) {
      const parts = [];
      for (const [k, v] of Object.entries(mq)) {
        if (v !== null && v !== undefined && v !== '') {
          parts.push(`${k}: ${Array.isArray(v) ? v.join(', ') : String(v)}`);
        }
      }
      dom.mqStrip.appendChild(el('div', 'card-summary', parts.length ? parts.join(' · ') : sessionKey));
    }
  }

  function formatSessionRole(role) {
    const r = String(role || 'orchestrator').trim().toLowerCase();
    if (r === 'pm') return 'PM';
    if (r === 'cos' || r === 'orchestrator') return 'CoS';
    if (r === 'builder' || r === 'worker') return 'Worker';
    return String(role || 'Session');
  }

  function classifyRoleFallback(rawRole, rawName) {
    const role = String(rawRole || '').trim().toLowerCase();
    const name = String(rawName || '').trim().toLowerCase();
    if (role === 'pm' || name === 'pm' || name.startsWith('bs-pm-')) {
      return { short_badge: '[PM]', css_class: 'role-pm', bold: true };
    }
    if (role === 'orchestrator' || role === 'cos' || role === 'chief' || name === 'coordinator' || name === 'orchestrator' || name === 'chief of staff' || (name.startsWith('bs-') && !name.startsWith('bs-pm-'))) {
      return { short_badge: '[CoS]', css_class: 'role-cos', bold: true };
    }
    if (role === 'cto' || name === 'cto' || name.startsWith('cto-')) {
      return { short_badge: '[CTO]', css_class: 'role-cto', bold: true };
    }
    const acornIdx = name.indexOf('acorn-');
    if (acornIdx >= 0) {
      const cartridge = name.slice(acornIdx + 'acorn-'.length).replace(/^-+|-+$/g, '');
      return { short_badge: cartridge ? `[SME:${cartridge}]` : '[SME]', css_class: 'role-acorn-sme', bold: true };
    }
    if (role === 'acorn' || role === 'sme' || role === 'specialist' || role === 'acorn_sme' || role === 'acorn-sme') {
      return { short_badge: '[SME]', css_class: 'role-acorn-sme', bold: true };
    }
    if (role === 'critic' || name === 'critic' || name.startsWith('critic-') || name === 'qa-builder' || name.startsWith('qa-builder-') || name.startsWith('qa-')) {
      return { short_badge: '[CRITIC]', css_class: 'role-critic', bold: true };
    }
    return { short_badge: '[BLDR]', css_class: 'role-builder', bold: false };
  }

  function renderRolePill(roleBadge, fallbackRole, fallbackName) {
    const badge = (roleBadge && roleBadge.css_class && roleBadge.short_badge)
      ? roleBadge
      : classifyRoleFallback(fallbackRole, fallbackName);
    const cls = `pill role-pill ${badge.css_class}${badge.bold ? ' role-bold' : ''}`;
    const pill = el('span', cls, badge.short_badge);
    if (badge.label) {
      pill.title = badge.label;
    }
    return pill;
  }

  function syncSessionPicker() {
    const sessions = state.fleet.sessions || [];
    const prevKey = state.selectedSession ? `${state.selectedHost || 'local'}/${state.selectedSession}` : '';
    clearNode(dom.sessionSelect);

    if (sessions.length === 0) {
      const opt = el('option', null, 'No active sessions');
      opt.value = '';
      dom.sessionSelect.appendChild(opt);
      return;
    }

    let foundPrev = false;
    for (const s of sessions) {
      const host = s.host || 'local';
      const val = `${host}/${s.session}`;
      const opt = el('option', null, `${formatSessionRole(s.role)} · ${s.session} (${host})`);
      opt.value = val;
      if (val === prevKey) {
        foundPrev = true;
      }
      dom.sessionSelect.appendChild(opt);
    }

    if (foundPrev) {
      dom.sessionSelect.value = prevKey;
    } else if (!prevKey) {
      const first = sessions[0];
      state.selectedHost = first.host || 'local';
      state.selectedSession = first.session;
      dom.sessionSelect.value = `${state.selectedHost}/${state.selectedSession}`;
      loadSessionDetail();
    } else {
      const opt = el('option', null, `Session · ${state.selectedSession} (${state.selectedHost || 'local'})`);
      opt.value = prevKey;
      dom.sessionSelect.appendChild(opt);
      dom.sessionSelect.value = prevKey;
    }
  }

  function selectSession(host, session) {
    state.selectedHost = host;
    state.selectedSession = session;
    const key = `${host}/${session}`;
    if (dom.sessionSelect.querySelector(`option[value="${CSS.escape(key)}"]`)) {
      dom.sessionSelect.value = key;
    }
    state.activeDoc = null;
    stopChatPoll();
    loadSessionDetail();
  }

  async function loadSessionDetail() {
    if (!state.selectedHost || !state.selectedSession) {
      return;
    }
    await Promise.all([loadDocsList(), loadChatHistory()]);
  }

  function classifyDocFolder(docPath) {
    const p = String(docPath || '');
    if (!p.includes('/')) {
      return { key: 'root', label: 'Root', rel: p, order: 0 };
    }
    if (p.startsWith('docs/')) {
      return { key: 'docs', label: 'Docs', rel: p.slice('docs/'.length), order: 1 };
    }
    if (p.startsWith('architecture/')) {
      return { key: 'architecture', label: 'Architecture', rel: p.slice('architecture/'.length), order: 2 };
    }
    if (p.startsWith('security/')) {
      return { key: 'security', label: 'Security', rel: p.slice('security/'.length), order: 3 };
    }
    if (p.startsWith('.bsq/contracts/')) {
      return { key: 'contracts', label: 'Contracts', rel: p.slice('.bsq/contracts/'.length), order: 4 };
    }
    if (p.startsWith('.bsq/verdicts/')) {
      return { key: 'verdicts', label: 'Verdicts', rel: p.slice('.bsq/verdicts/'.length), order: 5 };
    }
    const firstSlash = p.indexOf('/');
    const top = firstSlash > 0 ? p.slice(0, firstSlash) : 'Other';
    return { key: `other:${top}`, label: top, rel: firstSlash > 0 ? p.slice(firstSlash + 1) : p, order: 6 };
  }

  function groupDocsByFolder(docs) {
    const groups = new Map();
    for (const doc of docs || []) {
      const info = classifyDocFolder(doc.path);
      if (!groups.has(info.key)) {
        groups.set(info.key, {
          key: info.key,
          label: info.label,
          order: info.order,
          items: [],
        });
      }
      groups.get(info.key).items.push({ doc, rel: info.rel });
    }
    return Array.from(groups.values()).sort((a, b) => {
      if (a.order !== b.order) return a.order - b.order;
      return a.label.localeCompare(b.label);
    });
  }

  function renderBrowseQuickPills() {
    if (!dom.browseQuickPills) return;
    clearNode(dom.browseQuickPills);
    if (!state.docs || state.docs.length === 0) {
      dom.browseQuickPills.hidden = true;
      return;
    }
    const rootDocs = state.docs.filter((d) => d.path && !d.path.includes('/'));
    const quickDocs = (rootDocs.length > 0 ? rootDocs : state.docs).slice(0, 8);
    const activePath = state.activeDoc ? (state.activeDoc.path || '') : '';
    for (const doc of quickDocs) {
      const label = doc.path.split('/').pop() || doc.path;
      const pill = el('button', doc.path === activePath ? 'file-pill is-active' : 'file-pill', label);
      pill.type = 'button';
      pill.title = doc.path;
      pill.addEventListener('click', () => openDoc(doc.path));
      dom.browseQuickPills.appendChild(pill);
    }
    dom.browseQuickPills.hidden = false;
  }

  function formatDocSize(bytes) {
    const n = Number(bytes) || 0;
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  }

  async function loadDocsList() {
    const reqSeq = ++state.docsRequestSeq;
    const host = encodeURIComponent(state.selectedHost);
    const session = encodeURIComponent(state.selectedSession);
    clearNode(dom.browseList);
    if (dom.browseQuickPills) {
      clearNode(dom.browseQuickPills);
      dom.browseQuickPills.hidden = true;
    }
    dom.browseViewer.hidden = true;
    dom.browseList.hidden = false;

    try {
      const data = await apiGet(`./api/v1/sessions/${host}/${session}/docs`);
      if (reqSeq !== state.docsRequestSeq) {
        return;
      }
      state.docs = data.docs || [];
      renderBrowseQuickPills();
      clearNode(dom.browseList);
      if (state.docs.length === 0) {
        dom.browseList.appendChild(el('div', 'empty-state', 'No readable docs or contracts in this workspace.'));
        return;
      }
      const folders = groupDocsByFolder(state.docs);
      for (const folder of folders) {
        const details = el('details', 'browse-folder');
        const defaultOpen = folder.key === 'root' || folders.length <= 2;
        const isCollapsed = state.browseCollapsedFolders.has(folder.key);
        if (defaultOpen ? !isCollapsed : state.browseCollapsedFolders.has(`open:${folder.key}`)) {
          details.open = true;
        }
        details.addEventListener('toggle', () => {
          if (defaultOpen) {
            if (details.open) {
              state.browseCollapsedFolders.delete(folder.key);
            } else {
              state.browseCollapsedFolders.add(folder.key);
            }
          } else if (details.open) {
            state.browseCollapsedFolders.add(`open:${folder.key}`);
          } else {
            state.browseCollapsedFolders.delete(`open:${folder.key}`);
          }
        });

        const summary = el('summary', 'browse-folder-summary');
        summary.appendChild(el('span', 'browse-folder-name', folder.label));
        summary.appendChild(el('span', 'badge', String(folder.items.length)));
        details.appendChild(summary);

        const list = el('div', 'browse-folder-items');
        for (const item of folder.items) {
          const btn = el('button', 'doc-item');
          btn.type = 'button';
          btn.title = item.doc.path;
          btn.appendChild(el('span', 'doc-item-path', item.rel));
          btn.appendChild(el('span', 'doc-size', formatDocSize(item.doc.size)));
          btn.addEventListener('click', () => openDoc(item.doc.path));
          list.appendChild(btn);
        }
        details.appendChild(list);
        dom.browseList.appendChild(details);
      }
    } catch (err) {
      if (reqSeq !== state.docsRequestSeq) {
        return;
      }
      clearNode(dom.browseList);
      dom.browseList.appendChild(el('div', 'empty-state', `Unable to load docs: ${err.message}`));
    }
  }

  async function openDoc(docPath) {
    const host = encodeURIComponent(state.selectedHost);
    const session = encodeURIComponent(state.selectedSession);
    const encodedPath = docPath.split('/').map(encodeURIComponent).join('/');
    try {
      const doc = await apiGet(`./api/v1/sessions/${host}/${session}/docs/${encodedPath}`);
      state.activeDoc = doc;
      renderBrowseQuickPills();
      dom.browseDocPath.textContent = doc.path || docPath;
      clearNode(dom.browseDocBody);
      renderDocContent(dom.browseDocBody, doc.path || docPath, doc.content || '');
      dom.browseList.hidden = true;
      dom.browseViewer.hidden = false;
    } catch (err) {
      showToast(`Failed to read doc: ${err.message}`, true);
    }
  }

  // Safe DOM-only renderer: never assigns innerHTML from untrusted content.
  function renderDocContent(container, path, content) {
    const lower = path.toLowerCase();
    if (lower.endsWith('.mmd') && window.BSQMermaid) {
      window.BSQMermaid.render(container, content);
      return;
    }
    if (lower.endsWith('.json')) {
      renderJSONBlock(container, content);
      return;
    }
    if (lower.endsWith('.yaml') || lower.endsWith('.yml')) {
      const pre = el('pre');
      pre.appendChild(el('code', null, content));
      container.appendChild(pre);
      return;
    }
    if (lower.endsWith('.diff') || lower.endsWith('.patch')) {
      renderDiffBlock(container, content);
      return;
    }
    renderMarkdown(container, content);
  }

  function renderJSONBlock(container, raw) {
    const pre = el('pre');
    let text = raw;
    try {
      text = JSON.stringify(JSON.parse(raw), null, 2);
    } catch (_err) {
      pre.textContent = raw;
      container.appendChild(pre);
      return;
    }
    const tokenRe = /("(\\u[a-zA-Z0-9]{4}|\\[^u]|[^\\"])*"(\s*:)?|\b(true|false|null)\b|-?\d+(?:\.\d*)?(?:[eE][+-]?\d+)?)/g;
    let lastIdx = 0;
    let match;
    while ((match = tokenRe.exec(text)) !== null) {
      if (match.index > lastIdx) {
        pre.appendChild(document.createTextNode(text.slice(lastIdx, match.index)));
      }
      const tok = match[0];
      let cls = 'json-num';
      if (tok.startsWith('"')) {
        cls = tok.endsWith(':') ? 'json-key' : 'json-str';
      } else if (tok === 'true' || tok === 'false') {
        cls = 'json-bool';
      } else if (tok === 'null') {
        cls = 'json-null';
      }
      pre.appendChild(el('span', cls, tok));
      lastIdx = tokenRe.lastIndex;
    }
    if (lastIdx < text.length) {
      pre.appendChild(document.createTextNode(text.slice(lastIdx)));
    }
    container.appendChild(pre);
  }

  function renderDiffBlock(container, raw) {
    const pre = el('pre');
    for (const line of raw.split('\n')) {
      let cls = '';
      if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('@@')) {
        cls = 'diff-hunk';
      } else if (line.startsWith('+')) {
        cls = 'diff-add';
      } else if (line.startsWith('-')) {
        cls = 'diff-del';
      }
      if (cls) {
        pre.appendChild(el('span', cls, line));
      } else {
        pre.appendChild(document.createTextNode(`${line}\n`));
      }
    }
    container.appendChild(pre);
  }

  function appendInlineMarkdown(parent, text) {
    const inlineRe = /(`[^`]+`|\*\*[^*]+\*\*|\[([^\]]+)\]\(([^)]+)\))/g;
    let last = 0;
    let m;
    while ((m = inlineRe.exec(text)) !== null) {
      if (m.index > last) {
        parent.appendChild(document.createTextNode(text.slice(last, m.index)));
      }
      const full = m[0];
      if (full.startsWith('`')) {
        parent.appendChild(el('code', null, full.slice(1, -1)));
      } else if (full.startsWith('**')) {
        parent.appendChild(el('strong', null, full.slice(2, -2)));
      } else {
        const href = m[3].trim();
        if (/^(https?:\/\/|\/)/i.test(href)) {
          const a = el('a', null, m[2]);
          a.href = href;
          a.target = '_blank';
          a.rel = 'noopener noreferrer';
          parent.appendChild(a);
        } else {
          parent.appendChild(document.createTextNode(m[2]));
        }
      }
      last = inlineRe.lastIndex;
    }
    if (last < text.length) {
      parent.appendChild(document.createTextNode(text.slice(last)));
    }
  }

  function renderMarkdown(container, raw) {
    const lines = raw.replace(/\r\n/g, '\n').split('\n');
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      if (line.startsWith('```')) {
        const lang = line.slice(3).trim().toLowerCase();
        const codeLines = [];
        i += 1;
        while (i < lines.length && !lines[i].startsWith('```')) {
          codeLines.push(lines[i]);
          i += 1;
        }
        const body = codeLines.join('\n');
        if (lang === 'mermaid' && window.BSQMermaid) {
          window.BSQMermaid.render(container, body);
        } else if (lang === 'diff' || lang === 'patch') {
          renderDiffBlock(container, body);
        } else if (lang === 'json') {
          renderJSONBlock(container, body);
        } else {
          const pre = el('pre');
          pre.appendChild(el('code', null, body));
          container.appendChild(pre);
        }
        i += 1;
        continue;
      }

      const heading = /^(#{1,6})\s+(.+)$/.exec(line);
      if (heading) {
        const h = el(`h${heading[1].length}`);
        appendInlineMarkdown(h, heading[2]);
        container.appendChild(h);
        i += 1;
        continue;
      }

      if (/^---+$/.test(line.trim())) {
        container.appendChild(el('hr'));
        i += 1;
        continue;
      }

      if (line.startsWith('> ')) {
        const bq = el('blockquote');
        appendInlineMarkdown(bq, line.slice(2));
        container.appendChild(bq);
        i += 1;
        continue;
      }

      if (/^\s*[-*]\s+/.test(line)) {
        const ul = el('ul');
        while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) {
          const li = el('li');
          appendInlineMarkdown(li, lines[i].replace(/^\s*[-*]\s+/, ''));
          ul.appendChild(li);
          i += 1;
        }
        container.appendChild(ul);
        continue;
      }

      if (/^\s*\d+\.\s+/.test(line)) {
        const ol = el('ol');
        while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
          const li = el('li');
          appendInlineMarkdown(li, lines[i].replace(/^\s*\d+\.\s+/, ''));
          ol.appendChild(li);
          i += 1;
        }
        container.appendChild(ol);
        continue;
      }

      if (line.includes('|') && i + 1 < lines.length && /^\s*\|?(\s*:?-+:?\s*\|)+\s*:?-+:?\s*\|?\s*$/.test(lines[i + 1])) {
        const parseRow = (rowStr) => rowStr.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map((c) => c.trim());
        const headers = parseRow(line);
        const tableWrap = el('div', 'table-wrap');
        const table = el('table');
        const thead = el('thead');
        const hr = el('tr');
        for (const h of headers) {
          const th = el('th');
          appendInlineMarkdown(th, h);
          hr.appendChild(th);
        }
        thead.appendChild(hr);
        table.appendChild(thead);

        const tbody = el('tbody');
        i += 2;
        while (i < lines.length && lines[i].includes('|') && lines[i].trim() !== '') {
          const cells = parseRow(lines[i]);
          const tr = el('tr');
          for (let c = 0; c < headers.length; c += 1) {
            const td = el('td');
            appendInlineMarkdown(td, cells[c] || '');
            tr.appendChild(td);
          }
          tbody.appendChild(tr);
          i += 1;
        }
        table.appendChild(tbody);
        tableWrap.appendChild(table);
        container.appendChild(tableWrap);
        continue;
      }

      if (!line.trim()) {
        i += 1;
        continue;
      }

      const p = el('p');
      appendInlineMarkdown(p, line);
      container.appendChild(p);
      i += 1;
    }
  }

  async function loadChatHistory() {
    const host = encodeURIComponent(state.selectedHost);
    const session = encodeURIComponent(state.selectedSession);
    const reqKey = `${state.selectedHost}\u0000${state.selectedSession}`;
    state.chatLoadSeq = (state.chatLoadSeq || 0) + 1;
    const seq = state.chatLoadSeq;
    try {
      const data = await apiGet(`./api/v1/sessions/${host}/${session}/chat`);
      // Ignore stale responses (session switched or a newer load started).
      if (seq !== state.chatLoadSeq || reqKey !== `${state.selectedHost}\u0000${state.selectedSession}`) {
        return;
      }
      state.chatMessages = data.messages || [];
      state.lastAssistantId = latestAssistantId(state.chatMessages);
      state.seenChatIds = new Set(state.chatMessages.map((m) => m.id).filter(Boolean));
      for (const m of state.chatMessages) {
        if (m.id && state.optimisticChatById.has(m.id)) {
          state.optimisticChatById.delete(m.id);
        }
      }
      renderChatFeed(state.chatRenderedKey !== reqKey);
      state.chatRenderedKey = reqKey;
    } catch (err) {
      clearNode(dom.chatFeed);
      dom.chatFeed.appendChild(el('div', 'empty-state', `Unable to load chat: ${err.message}`));
    }
  }

  function latestAssistantId(messages) {
    for (let i = messages.length - 1; i >= 0; i -= 1) {
      if (messages[i].source === 'assistant_response') {
        return messages[i].id || '';
      }
    }
    return '';
  }

  function isDesktopLayout() {
    return typeof window.matchMedia === 'function'
      ? window.matchMedia('(min-width: 1024px)').matches
      : window.innerWidth >= 1024;
  }

  function isChatActive() {
    return state.detailMode === 'chat'
      && (state.activeTab === 'chat' || isDesktopLayout())
      && !!state.selectedHost && !!state.selectedSession;
  }

  function stopChatPoll() {
    if (state.chatPollTimer) {
      window.clearTimeout(state.chatPollTimer);
      state.chatPollTimer = null;
    }
    state.chatPollKey = '';
  }

  // Bounded fallback after POST /chat for clients where SSE is suspended
  // (iOS Home Screen PWAs). Stops on a new assistant reply, session switch,
  // leaving the chat view, or after CHAT_POLL_MAX_MS.
  function startChatPoll() {
    stopChatPoll();
    const key = `${state.selectedHost}\u0000${state.selectedSession}`;
    const startedAt = Date.now();
    const baseline = state.lastAssistantId || '';
    state.chatPollKey = key;
    const tick = async () => {
      if (state.chatPollKey !== key || !isChatActive()
        || `${state.selectedHost}\u0000${state.selectedSession}` !== key
        || Date.now() - startedAt > CHAT_POLL_MAX_MS) {
        stopChatPoll();
        return;
      }
      if (document.visibilityState === 'visible') {
        await loadChatHistory();
        if (state.chatPollKey === key && (state.lastAssistantId || '') !== baseline) {
          stopChatPoll();
          return;
        }
      }
      if (state.chatPollKey === key) {
        state.chatPollTimer = window.setTimeout(tick, CHAT_POLL_INTERVAL_MS);
      }
    };
    state.chatPollTimer = window.setTimeout(tick, CHAT_POLL_INTERVAL_MS);
  }

  function chatNearBottom() {
    const feed = dom.chatFeed;
    return feed.scrollHeight - feed.scrollTop - feed.clientHeight < 80;
  }

  // Re-fetch chat when the active session leaves "working" (reply likely landed).
  function noteFleetTransitions(prevFleet, nextFleet) {
    if (!isChatActive()) {
      return;
    }
    const find = (fleet) => ((fleet && fleet.sessions) || []).find((x) =>
      (x.host || 'local') === state.selectedHost && x.session === state.selectedSession);
    const before = find(prevFleet);
    const after = find(nextFleet);
    if (!before || !after) {
      return;
    }
    const wasWorking = before.state === 'working';
    const nowDone = after.state === 'waiting' || after.state === 'idle';
    if ((wasWorking && nowDone) || (before.last_activity !== after.last_activity && after.last_activity)) {
      loadChatHistory();
    }
  }

  function renderChatStatusLabel(status) {
    if (status === 'sending') return 'Sending…';
    if (status === 'failed') return 'Failed';
    if (status === 'sent') return 'Sent';
    return '';
  }

  function renderChatFeed(forceScroll) {
    const stick = forceScroll === true || chatNearBottom();
    const prevTop = dom.chatFeed.scrollTop;
    clearNode(dom.chatFeed);
    const combined = [...state.chatMessages];
    for (const opt of state.optimisticChatById.values()) {
      if (opt.host !== state.selectedHost || opt.session !== state.selectedSession) {
        continue;
      }
      if (opt.id && state.seenChatIds.has(opt.id)) {
        continue;
      }
      combined.push(opt);
    }

    if (combined.length === 0) {
      dom.chatFeed.appendChild(el('div', 'empty-state', 'No messages yet for this session.'));
      return;
    }
    for (const msg of combined) {
      const isWeb = msg.source === 'web' || msg.source === 'transcript_user';
      const box = el('article', isWeb ? 'chat-msg chat-msg-web' : 'chat-msg');
      const head = el('div', 'chat-msg-head');
      head.appendChild(el('span', null, `${msg.from || msg.source || 'agent'}`));
      const metaRight = el('span', 'chat-msg-meta-right');
      if (isWeb) {
        const statusText = msg.source === 'web' ? renderChatStatusLabel(msg.status || 'sent') : '';
        if (statusText) {
          const statusClass = msg.status === 'failed'
            ? 'chat-status chat-status-failed'
            : (msg.status === 'sending' ? 'chat-status chat-status-sending' : 'chat-status chat-status-sent');
          metaRight.appendChild(el('span', statusClass, statusText));
        }
      }
      metaRight.appendChild(el('span', null, formatTime(msg.timestamp)));
      head.appendChild(metaRight);
      box.appendChild(head);
      const body = el('div', 'chat-msg-body chat-md');
      renderMarkdown(body, String(msg.text || ''));
      box.appendChild(body);
      dom.chatFeed.appendChild(box);
    }
    dom.chatFeed.scrollTop = stick ? dom.chatFeed.scrollHeight : prevTop;
  }

  function setActiveTab(tab) {
    state.activeTab = tab;
    if (tab !== 'stats' && tab !== 'governance' && tab !== 'kanban') {
      state.lastNonStatsTab = tab;
    }
    if (tab !== 'chat') {
      stopChatPoll();
    }
    dom.shell.dataset.activeTab = tab;
    for (const btn of dom.navButtons) {
      btn.classList.toggle('is-active', btn.dataset.tab === tab);
    }
    if (dom.desktopStatsToggle) {
      const isStats = tab === 'stats';
      dom.desktopStatsToggle.classList.toggle('is-active', isStats);
      dom.desktopStatsToggle.setAttribute('aria-pressed', String(isStats));
    }
    if (dom.desktopGovernanceToggle) {
      const isGov = tab === 'governance';
      dom.desktopGovernanceToggle.classList.toggle('is-active', isGov);
      dom.desktopGovernanceToggle.setAttribute('aria-pressed', String(isGov));
    }
    if (dom.desktopKanbanToggle) {
      const isKanban = tab === 'kanban';
      dom.desktopKanbanToggle.classList.toggle('is-active', isKanban);
      dom.desktopKanbanToggle.setAttribute('aria-pressed', String(isKanban));
    }
    if (tab === 'browse') {
      setDetailMode('browse');
    } else if (tab === 'chat') {
      setDetailMode('chat');
    } else if (tab === 'stats') {
      fetchStats();
    } else if (tab === 'governance') {
      fetchGovernance();
    } else if (tab === 'kanban' && typeof window.bsqKanbanActivate === 'function') {
      window.bsqKanbanActivate();
    }
  }

  function setDetailMode(mode) {
    state.detailMode = mode;
    if (mode !== 'chat') {
      stopChatPoll();
    }
    const isBrowse = mode === 'browse';
    dom.detailBrowseBtn.classList.toggle('is-active', isBrowse);
    dom.detailBrowseBtn.setAttribute('aria-selected', String(isBrowse));
    dom.detailChatBtn.classList.toggle('is-active', !isBrowse);
    dom.detailChatBtn.setAttribute('aria-selected', String(!isBrowse));
    dom.panelBrowse.hidden = !isBrowse;
    dom.panelChat.hidden = isBrowse;
  }

  async function fetchHealth() {
    try {
      const health = await apiGet('./api/v1/health');
      if (health && health.identity && health.identity.login) {
        state.identityLogin = health.identity.login;
        if (dom.identityLabel) {
          dom.identityLabel.textContent = health.identity.login;
        }
      }
    } catch (_err) {
      // Non-fatal on initial probe.
    }
  }

  async function fetchApprovals() {
    try {
      const data = await apiGet('./api/v1/approvals');
      applyApprovalsSnapshot(data);
    } catch (err) {
      showToast(`Approvals fetch failed: ${err.message}`, true);
    }
  }

  async function fetchFleet() {
    try {
      const report = await apiGet('./api/v1/fleet');
      const prevFleet = state.fleet;
      state.fleet = report || { sessions: [], unreachable_hosts: [] };
      noteFleetTransitions(prevFleet, state.fleet);
      syncFleetProjects();
      renderFleet();
      syncSessionPicker();
    } catch (err) {
      showToast(`Fleet fetch failed: ${err.message}`, true);
    }
  }

  function formatCount(n) {
    const num = Number(n) || 0;
    return num.toLocaleString();
  }

  function formatTokens(n) {
    const num = Number(n) || 0;
    if (num >= 1000000) {
      return `${(num / 1000000).toFixed(2)}M`;
    }
    if (num >= 1000) {
      return `${(num / 1000).toFixed(1)}k`;
    }
    return String(Math.round(num));
  }

  function formatPct(n) {
    const num = Number(n) || 0;
    return `${num.toFixed(1)}%`;
  }

  function formatUSD(n) {
    const num = Number(n) || 0;
    return `$${num.toFixed(2)}`;
  }

  function makeStatsKV(label, val) {
    const row = el('div', 'stats-kv');
    row.appendChild(el('span', 'stats-kv-label', label));
    row.appendChild(el('span', 'stats-kv-val', val));
    return row;
  }

  function makeStatsCard(title, primaryVal, kvs, extraNode) {
    const card = el('article', 'stats-card');
    card.appendChild(el('h2', 'stats-card-title', title));
    card.appendChild(el('div', 'stats-card-primary', primaryVal));
    const list = el('div', 'stats-kv-list');
    for (const [k, v] of kvs) {
      list.appendChild(makeStatsKV(k, v));
    }
    card.appendChild(list);
    if (extraNode) {
      card.appendChild(extraNode);
    }
    return card;
  }

  function syncFleetProjects() {
    const projects = new Set();
    let activeProject = '';
    if (state.fleet && state.fleet.project) {
      projects.add(state.fleet.project);
      activeProject = state.fleet.project;
    }
    const sessions = (state.fleet && state.fleet.sessions) || [];
    for (const s of sessions) {
      if (s.project) {
        projects.add(s.project);
        if (!activeProject && s.state && s.state !== 'idle') {
          activeProject = s.project;
        }
      }
    }
    state.fleetProjects = Array.from(projects).sort();
    if (!state.statsProject && activeProject) {
      state.statsProject = activeProject;
    } else if (!state.statsProject && state.fleetProjects.length > 0) {
      state.statsProject = state.fleetProjects[0];
    }

    if (dom.statsProjectSelect) {
      clearNode(dom.statsProjectSelect);
      const autoOpt = el('option', null, 'Auto Project');
      autoOpt.value = '';
      dom.statsProjectSelect.appendChild(autoOpt);
      for (const p of state.fleetProjects) {
        const opt = el('option', null, p);
        opt.value = p;
        dom.statsProjectSelect.appendChild(opt);
      }
      dom.statsProjectSelect.value = state.statsProject || '';
      dom.statsProjectSelect.hidden = state.fleetProjects.length === 0 && state.statsScope !== 'project';
    }

    if (dom.summaryProjectSelect) {
      clearNode(dom.summaryProjectSelect);
      const autoOpt = el('option', null, 'Auto (Current)');
      autoOpt.value = '';
      dom.summaryProjectSelect.appendChild(autoOpt);
      for (const p of state.fleetProjects) {
        const opt = el('option', null, p);
        opt.value = p;
        dom.summaryProjectSelect.appendChild(opt);
      }
      dom.summaryProjectSelect.value = state.summaryProject || '';
    }
  }

  function setStatsScope(scope) {
    state.statsScope = scope;
    for (const btn of dom.statsScopeBtns) {
      const active = btn.dataset.statsScope === scope;
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-selected', String(active));
    }
    if (dom.statsProjectSelect) {
      dom.statsProjectSelect.hidden = state.fleetProjects.length === 0 && scope !== 'project';
    }
    fetchStats();
  }

  function setStatsSince(since) {
    state.statsSince = since;
    for (const btn of dom.statsSinceBtns) {
      const active = btn.dataset.statsSince === since;
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-selected', String(active));
    }
    fetchStats();
  }

  async function fetchStats() {
    if (!dom.statsKpis) return;
    state.statsLoading = true;
    state.statsError = null;
    if (dom.statsRefreshBtn) {
      dom.statsRefreshBtn.disabled = true;
    }
    if (!state.statsReport) {
      renderStats();
    }
    try {
      let url = `./api/v1/stats?scope=${encodeURIComponent(state.statsScope)}&since=${encodeURIComponent(state.statsSince)}`;
      if (state.statsProject) {
        url += `&project=${encodeURIComponent(state.statsProject)}`;
      }
      const report = await apiGet(url);
      state.statsReport = report || null;
      state.statsError = null;
    } catch (err) {
      state.statsError = err.message || 'Failed to load stats';
      showToast(`Stats fetch failed: ${state.statsError}`, true);
    } finally {
      state.statsLoading = false;
      if (dom.statsRefreshBtn) {
        dom.statsRefreshBtn.disabled = false;
      }
      renderStats();
    }
  }

  function renderStats() {
    if (!dom.statsKpis || !dom.statsRollups) return;
    clearNode(dom.statsKpis);
    clearNode(dom.statsRollups);
    if (dom.statsWarnings) {
      clearNode(dom.statsWarnings);
      dom.statsWarnings.hidden = true;
    }

    if (state.statsLoading && !state.statsReport) {
      if (dom.statsMeta) dom.statsMeta.textContent = 'Loading metrics…';
      dom.statsRollups.appendChild(el('div', 'stats-empty', 'Collecting metrics…'));
      return;
    }

    if (state.statsError && !state.statsReport) {
      if (dom.statsMeta) dom.statsMeta.textContent = 'Metrics unavailable';
      dom.statsRollups.appendChild(el('div', 'stats-empty', `Unable to load metrics: ${state.statsError}`));
      return;
    }

    const rep = state.statsReport;
    if (!rep) {
      if (dom.statsMeta) dom.statsMeta.textContent = '';
      dom.statsRollups.appendChild(el('div', 'stats-empty', 'No metrics collected yet for this window.'));
      return;
    }

    const reposCount = Array.isArray(rep.repos) ? rep.repos.length : 0;
    const genStr = rep.generated_at ? new Date(rep.generated_at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '';
    if (dom.statsMeta) {
      const parts = [`Scope: ${rep.scope || state.statsScope}`, `Window: ${rep.window || state.statsSince}`];
      if (rep.project) parts.push(`Project: ${rep.project}`);
      parts.push(`Repos: ${reposCount}`);
      if (genStr) parts.push(`Updated ${genStr}`);
      dom.statsMeta.textContent = parts.join(' · ');
    }

    if (dom.statsWarnings) {
      const warnings = Array.isArray(rep.warnings) ? rep.warnings.filter(Boolean) : [];
      const notices = [];
      if (state.statsError) {
        notices.push(`Refresh failed (${state.statsError}) — showing cached local telemetry.`);
      }
      if (warnings.length > 0) {
        notices.push(`Partial / degraded data — showing local telemetry & cache (${warnings.length} notice${warnings.length === 1 ? '' : 's'}):`);
        for (const w of warnings) {
          notices.push(w);
        }
      }
      if (notices.length > 0) {
        dom.statsWarnings.hidden = false;
        for (const msg of notices) {
          dom.statsWarnings.appendChild(el('div', '', msg));
        }
      }
    }

    const totals = rep.totals || {};
    const d = totals.delivery || {};
    const q = totals.quality || {};
    const cq = totals.code_quality || {};
    const tk = totals.tokens || {};

    dom.statsKpis.appendChild(makeStatsCard(
      'Delivery',
      `${formatCount(d.prs_merged)} merged`,
      [
        ['PRs opened / closed', `${formatCount(d.prs_opened)} / ${formatCount(d.prs_closed)}`],
        ['Diff (+ / -)', `+${formatCount(d.additions)} / -${formatCount(d.deletions)}`],
        ['Net / Gross LoC', `${formatCount(d.net_loc)} / ${formatCount(d.gross_loc)}`],
      ],
    ));

    dom.statsKpis.appendChild(makeStatsCard(
      'Quality & Rework',
      formatPct(q.first_pass_approval_rate),
      [
        ['PRs evaluated', formatCount(q.prs_evaluated)],
        ['Critic rejected / bounced', formatCount(q.prs_rejected)],
        ['Critic bounce rounds', formatCount(q.critic_rounds)],
        ['1st-pass approved', formatCount(q.first_pass_approved)],
      ],
    ));

    let toolChips = null;
    const diags = cq.tool_diagnostics || {};
    const toolNames = Object.keys(diags).sort();
    if (toolNames.length > 0) {
      toolChips = el('div', 'stats-tool-chips');
      for (const name of toolNames) {
        const tc = diags[name] || {};
        toolChips.appendChild(el('span', 'stats-tool-chip', `${name}: ${formatCount(tc.errors)}e/${formatCount(tc.warnings)}w`));
      }
    }
    dom.statsKpis.appendChild(makeStatsCard(
      'Automated Code Quality',
      `${formatCount(cq.total_errors)} err · ${formatCount(cq.total_warnings)} warn`,
      [
        ['Lint pass rate', `${formatPct(cq.lint_pass_rate)} (${formatCount(cq.lint_passes)}/${formatCount(cq.lint_runs)})`],
        ['Test pass rate', `${formatPct(cq.test_pass_rate)} (${formatCount(cq.test_passes)}/${formatCount(cq.test_runs)})`],
      ],
      toolChips,
    ));

    dom.statsKpis.appendChild(makeStatsCard(
      'Tokens & Efficiency',
      formatUSD(tk.est_cost_usd),
      [
        ['In / Cached / Out', `${formatTokens(tk.input_tokens)} / ${formatTokens(tk.cached_tokens)} / ${formatTokens(tk.output_tokens)}`],
        ['Cache hit rate', formatPct(tk.cache_hit_rate)],
        ['Tokens / merged PR', formatTokens(tk.tokens_per_merged_pr)],
        ['Tokens / kLoC', formatTokens(tk.tokens_per_kloc)],
      ],
    ));

    const rollups = Array.isArray(rep.rollups) ? rep.rollups : [];
    dom.statsRollups.appendChild(el('h2', 'stats-section-title', `Rollup Breakdown (${rollups.length})`));
    if (rollups.length === 0) {
      dom.statsRollups.appendChild(el('div', 'stats-empty', 'No rollup activity recorded in this scope and window.'));
      return;
    }

    const wrap = el('div', 'stats-table-wrap');
    const table = el('table', 'stats-table');
    const thead = document.createElement('thead');
    const headRow = document.createElement('tr');
    for (const col of ['Key', 'Merged', 'LoC (+ / -)', '1st-Pass', 'Lint E/W', 'Tokens', 'Cache Hit']) {
      headRow.appendChild(el('th', '', col));
    }
    thead.appendChild(headRow);
    table.appendChild(thead);

    const tbody = document.createElement('tbody');
    for (const row of rollups) {
      const m = row.metrics || {};
      const rd = m.delivery || {};
      const rq = m.quality || {};
      const rcq = m.code_quality || {};
      const rtk = m.tokens || {};
      const totalTok = (Number(rtk.input_tokens) || 0) + (Number(rtk.output_tokens) || 0);
      const tr = document.createElement('tr');
      tr.appendChild(el('td', '', row.label || row.key || '—'));
      tr.appendChild(el('td', '', formatCount(rd.prs_merged)));
      tr.appendChild(el('td', '', `+${formatCount(rd.additions)} / -${formatCount(rd.deletions)}`));
      tr.appendChild(el('td', '', formatPct(rq.first_pass_approval_rate)));
      tr.appendChild(el('td', '', `${formatCount(rcq.total_errors)} / ${formatCount(rcq.total_warnings)}`));
      tr.appendChild(el('td', '', formatTokens(totalTok)));
      tr.appendChild(el('td', '', formatPct(rtk.cache_hit_rate)));
      tbody.appendChild(tr);
    }
    table.appendChild(tbody);
    wrap.appendChild(table);
    dom.statsRollups.appendChild(wrap);
  }

  function setGovernanceType(docType) {
    state.govType = docType || '';
    for (const btn of dom.govTypeBtns) {
      const active = (btn.dataset.govType || '') === state.govType;
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-selected', String(active));
    }
    fetchGovernance();
  }

  function syncGovernanceSelect(selectEl, values, currentVal, allLabel) {
    if (!selectEl) return;
    clearNode(selectEl);
    const allOpt = el('option', null, allLabel);
    allOpt.value = '';
    selectEl.appendChild(allOpt);
    for (const v of values || []) {
      const opt = el('option', null, v);
      opt.value = v;
      selectEl.appendChild(opt);
    }
    selectEl.value = values && values.includes(currentVal) ? currentVal : '';
  }

  function renderGovernanceBadges(doc) {
    const wrap = el('div', 'gov-badges');
    if (doc.type) {
      wrap.appendChild(el('span', 'gov-badge gov-badge-type', doc.type));
    }
    if (doc.status) {
      const st = String(doc.status).toLowerCase();
      wrap.appendChild(el('span', `gov-badge gov-badge-status-${st}`, doc.status));
    }
    if (doc.repo) {
      wrap.appendChild(el('span', 'gov-badge', doc.repo));
    }
    if (doc.inferred) {
      const label = doc.confidence
        ? `Inferred Backfill · ${doc.confidence}`
        : 'Inferred Backfill';
      wrap.appendChild(el('span', 'gov-badge gov-badge-inferred', label));
    }
    return wrap;
  }

  async function fetchGovernance() {
    if (state.govLoading) return;
    state.govLoading = true;
    state.govError = null;
    if (dom.govRefreshBtn) {
      dom.govRefreshBtn.disabled = true;
    }
    const params = new URLSearchParams();
    if (state.govRepo) params.set('repo', state.govRepo);
    if (state.govType) params.set('type', state.govType);
    if (state.govStatus) params.set('status', state.govStatus);
    if (state.govInferredOnly) params.set('inferred', 'true');
    const qs = params.toString();
    try {
      const inv = await apiGet(`./api/v1/governance${qs ? `?${qs}` : ''}`);
      state.govInventory = inv;
      const facets = (inv && inv.facets) || {};
      syncGovernanceSelect(dom.govRepoSelect, facets.repos || [], state.govRepo, 'All Repos');
      syncGovernanceSelect(dom.govStatusSelect, facets.statuses || [], state.govStatus, 'All Statuses');
    } catch (err) {
      state.govError = err.message || 'Failed to load governance docs';
    } finally {
      state.govLoading = false;
      if (dom.govRefreshBtn) {
        dom.govRefreshBtn.disabled = false;
      }
      renderGovernance();
    }
  }

  async function openGovernanceDoc(repo, relPath) {
    const params = new URLSearchParams({ repo, path: relPath });
    try {
      const doc = await apiGet(`./api/v1/governance/doc?${params.toString()}`);
      state.govActiveDoc = doc;
      renderGovernance();
    } catch (err) {
      showToast(err.message || 'Failed to open governance document', true);
    }
  }

  function closeGovernanceDoc() {
    state.govActiveDoc = null;
    renderGovernance();
  }

  function renderGovernance() {
    if (!dom.govList || !dom.govViewer) return;

    const inv = state.govInventory;
    const docs = (inv && Array.isArray(inv.docs)) ? inv.docs : [];
    if (dom.govCount) {
      dom.govCount.textContent = String(docs.length);
    }

    if (dom.govWarnings) {
      clearNode(dom.govWarnings);
      const warnings = (inv && Array.isArray(inv.warnings)) ? inv.warnings : [];
      if (warnings.length > 0) {
        dom.govWarnings.hidden = false;
        for (const w of warnings) {
          dom.govWarnings.appendChild(el('div', null, w));
        }
      } else {
        dom.govWarnings.hidden = true;
      }
    }

    if (state.govActiveDoc) {
      const doc = state.govActiveDoc;
      dom.govList.hidden = true;
      dom.govViewer.hidden = false;
      if (dom.govDocPath) {
        dom.govDocPath.textContent = `${doc.repo ? `${doc.repo} · ` : ''}${doc.rel_path || ''}`;
      }
      if (dom.govDocMeta) {
        clearNode(dom.govDocMeta);
        if (doc.id || doc.title) {
          dom.govDocMeta.appendChild(el('strong', null, `${doc.id ? `${doc.id}: ` : ''}${doc.title || ''}`));
        }
        dom.govDocMeta.appendChild(renderGovernanceBadges(doc));
        if (doc.date) {
          dom.govDocMeta.appendChild(el('span', null, `Date: ${doc.date}`));
        }
        if (Array.isArray(doc.owners) && doc.owners.length > 0) {
          dom.govDocMeta.appendChild(el('span', null, `Owners: ${doc.owners.join(', ')}`));
        }
        if (doc.risk_level) {
          dom.govDocMeta.appendChild(el('span', null, `Risk: ${doc.risk_level}`));
        }
        if (Array.isArray(doc.evidence) && doc.evidence.length > 0) {
          dom.govDocMeta.appendChild(el('span', null, `Evidence: ${doc.evidence.join(', ')}`));
        }
      }
      if (dom.govDocBody) {
        clearNode(dom.govDocBody);
        renderMarkdown(dom.govDocBody, doc.body || doc.content || '');
      }
      return;
    }

    dom.govViewer.hidden = true;
    dom.govList.hidden = false;
    clearNode(dom.govList);

    if (state.govError) {
      dom.govList.appendChild(el('div', 'empty-state', state.govError));
      return;
    }
    if (!inv) {
      dom.govList.appendChild(el('div', 'empty-state', 'Loading governance documents...'));
      return;
    }
    if (docs.length === 0) {
      const hasFilter = Boolean(state.govRepo || state.govType || state.govStatus || state.govInferredOnly);
      if (hasFilter) {
        dom.govList.appendChild(el('div', 'empty-state', 'No governance documents match the current filters.'));
      } else {
        const empty = el('div', 'empty-state gov-empty-guidance');
        empty.appendChild(el('strong', null, 'No governance documents found'));
        empty.appendChild(el('p', null, 'Expected Markdown records under docs/requirements/functional, docs/requirements/non-functional, docs/decisions/adr, or docs/decisions/sdr.'));
        empty.appendChild(el('p', null, 'Run `bsq backfill` in your repository to infer and scaffold FR, NFR, ADR, and SDR documents.'));
        dom.govList.appendChild(empty);
      }
      return;
    }

    for (const doc of docs) {
      const card = el('button', 'gov-card');
      card.type = 'button';
      const head = el('div', 'gov-card-head');
      const titleWrap = el('div', 'gov-card-title');
      if (doc.id) {
        titleWrap.appendChild(el('span', 'gov-card-id', doc.id));
      }
      titleWrap.appendChild(document.createTextNode(doc.title || doc.rel_path || 'Untitled'));
      head.appendChild(titleWrap);
      head.appendChild(renderGovernanceBadges(doc));
      card.appendChild(head);
      card.appendChild(el('div', 'gov-card-path', doc.rel_path || ''));
      card.addEventListener('click', () => openGovernanceDoc(doc.repo || '', doc.rel_path || ''));
      dom.govList.appendChild(card);
    }
  }

  function setSSEStatus(connected) {
    state.sseConnected = connected;
    dom.ssePill.textContent = connected ? 'Live' : 'Reconnecting';
    dom.ssePill.className = connected ? 'pill pill-live' : 'pill pill-warn';
  }

  let sseNeedsResync = false;

  function connectSSE() {
    const es = new EventSource('./api/v1/events');
    es.onopen = () => {
      const wasDisconnected = sseNeedsResync;
      sseNeedsResync = false;
      setSSEStatus(true);
      if (wasDisconnected) {
        fetchApprovals();
        fetchFleet();
      }
    };
    es.onerror = () => {
      sseNeedsResync = true;
      setSSEStatus(false);
      es.close();
      window.setTimeout(connectSSE, SSE_RECONNECT_DELAY_MS);
    };

    es.addEventListener('fleet.tick', (ev) => {
      try {
        const data = JSON.parse(ev.data);
        if (data && Array.isArray(data.sessions)) {
          const prevFleet = state.fleet;
          state.fleet = data;
          noteFleetTransitions(prevFleet, data);
          renderFleet();
          syncSessionPicker();
        }
        if (typeof window.bsqKanbanOnFleetTick === 'function') {
          window.bsqKanbanOnFleetTick(data);
        }
      } catch (_err) {}
    });

    es.addEventListener('approvals.snapshot', (ev) => {
      try {
        applyApprovalsSnapshot(JSON.parse(ev.data));
      } catch (_err) {}
    });

    es.addEventListener('approval.opened', (ev) => {
      try {
        const ap = JSON.parse(ev.data);
        upsertApproval(ap);
        renderInbox();
      } catch (_err) {}
    });

    es.addEventListener('approval.resolved', (ev) => {
      try {
        const ap = JSON.parse(ev.data);
        upsertApproval(ap);
        renderInbox();
      } catch (_err) {}
    });

    es.addEventListener('chat.message', (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.host === state.selectedHost && msg.session === state.selectedSession) {
          if (msg.source === 'assistant_response') {
            // Live assistant reply: refetch the authoritative ordered feed.
            stopChatPoll();
            loadChatHistory();
            return;
          }
          if (msg.id && state.optimisticChatById.has(msg.id)) {
            state.optimisticChatById.delete(msg.id);
          }
          if (!msg.id || !state.seenChatIds.has(msg.id)) {
            if (msg.id) {
              state.seenChatIds.add(msg.id);
            }
            state.chatMessages.push(msg);
            renderChatFeed();
          }
        }
      } catch (_err) {}
    });

    es.addEventListener('mq.updated', (ev) => {
      try {
        const mq = JSON.parse(ev.data);
        if (mq && typeof mq === 'object') {
          const key = mq.session || 'default';
          state.mqBySession.set(key, mq);
          renderMergeQueueStrip();
          if (typeof window.bsqKanbanOnFleetTick === 'function') {
            window.bsqKanbanOnFleetTick(mq);
          }
        }
      } catch (_err) {}
    });
  }

  function updatePushUI() {
    const standalone = isStandalonePWA();
    const regularSafari = !standalone && isSafariBrowser();

    if (regularSafari) {
      dom.iosBanner.hidden = false;
      dom.enablePushBtn.hidden = true;
      dom.disablePushBtn.hidden = true;
      dom.pushStatusText.textContent = 'Add BorderSquirrel to your Home Screen to enable lock-screen push notifications.';
      return;
    }

    dom.iosBanner.hidden = true;
    if (!('serviceWorker' in navigator) || !('PushManager' in window)) {
      dom.enablePushBtn.hidden = true;
      dom.disablePushBtn.hidden = true;
      dom.pushStatusText.textContent = 'Web Push is not supported in this browser.';
      return;
    }

    if (state.pushSubscribed) {
      dom.enablePushBtn.hidden = true;
      dom.disablePushBtn.hidden = false;
      dom.pushStatusText.textContent = 'Lock-screen push notifications are active.';
    } else {
      dom.enablePushBtn.hidden = false;
      dom.disablePushBtn.hidden = true;
      dom.enablePushBtn.disabled = !(state.swReg && state.vapidKeyBytes);
      dom.pushStatusText.textContent = state.vapidKeyBytes
        ? 'Receive lock-screen alerts for blocked prompts and escalations.'
        : 'Push server key unavailable.';
    }
  }

  async function initPush() {
    updatePushUI();
    if (!('serviceWorker' in navigator)) {
      return;
    }

    try {
      await navigator.serviceWorker.register('./sw.js', { scope: './' });
      const [reg, keyPayload] = await Promise.all([
        navigator.serviceWorker.ready,
        apiGet('./api/v1/push/vapid-public-key').catch(() => null),
      ]);
      state.swReg = reg;
      if (keyPayload && keyPayload.public_key) {
        state.vapidKeyBytes = base64UrlToUint8Array(keyPayload.public_key);
      }
      if (reg && reg.pushManager) {
        const sub = await reg.pushManager.getSubscription();
        state.pushSubscribed = Boolean(sub);
      }
    } catch (_err) {
      // Keep UI usable even if push endpoint is not yet configured.
    }
    updatePushUI();
  }

  // Frame-1 user-gesture handler: zero awaits before Notification.requestPermission().
  function handleEnablePushClick() {
    if (!state.swReg || !state.vapidKeyBytes || !('Notification' in window)) {
      return;
    }
    const permPromise = Notification.requestPermission();
    permPromise
      .then((perm) => {
        if (perm !== 'granted') {
          showToast('Notification permission denied', true);
          return null;
        }
        return state.swReg.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey: state.vapidKeyBytes,
        });
      })
      .then((sub) => {
        if (!sub) {
          return null;
        }
        return apiPost('./api/v1/push/subscribe', sub.toJSON()).then(() => {
          state.pushSubscribed = true;
          updatePushUI();
          showToast('Push notifications enabled');
        });
      })
      .catch((err) => {
        showToast(`Push setup failed: ${err.message}`, true);
      });
  }

  async function handleDisablePushClick() {
    if (!state.swReg || !state.swReg.pushManager) {
      return;
    }
    try {
      const sub = await state.swReg.pushManager.getSubscription();
      if (sub) {
        await apiPost('./api/v1/push/unsubscribe', { endpoint: sub.endpoint }).catch(() => {});
        await sub.unsubscribe();
      }
      state.pushSubscribed = false;
      updatePushUI();
      showToast('Push notifications disabled');
    } catch (err) {
      showToast(`Disable failed: ${err.message}`, true);
    }
  }

  function applyDeepLink() {
    const params = new URLSearchParams(window.location.search);
    const approvalId = params.get('approval');
    if (approvalId) {
      state.highlightedApprovalId = approvalId;
      state.expandedApprovals.add(approvalId);
      setActiveTab('inbox');
    }
  }

  async function handleTestPushClick() {
    if (!dom.testPushBtn || !dom.testPushStatus) return;
    dom.testPushBtn.disabled = true;
    dom.testPushStatus.className = 'settings-desc';
    dom.testPushStatus.textContent = 'Sending test push…';
    try {
      const res = await apiPost('./api/v1/push/test', {});
      const sent = Number(res && res.sent) || 0;
      const failed = Number(res && res.failed) || 0;
      const pruned = Number(res && res.pruned) || 0;
      const parts = [`Sent: ${sent}`];
      if (failed > 0) parts.push(`Failed: ${failed}`);
      if (pruned > 0) parts.push(`Pruned: ${pruned}`);
      dom.testPushStatus.className = failed > 0 && sent === 0 ? 'settings-desc settings-desc-error' : 'settings-desc settings-desc-ok';
      dom.testPushStatus.textContent = parts.join(' · ');
      showToast(sent > 0 ? `Test push sent (${sent})` : 'Test push completed');
    } catch (err) {
      dom.testPushStatus.className = 'settings-desc settings-desc-error';
      dom.testPushStatus.textContent = `Test push failed: ${err.message}`;
      showToast(`Test push failed: ${err.message}`, true);
    } finally {
      dom.testPushBtn.disabled = false;
    }
  }

  function setSettingsOpen(open) {
    dom.settingsPanel.hidden = !open;
    dom.settingsToggle.setAttribute('aria-expanded', String(open));
  }

  function openStatusModal() {
    if (!dom.statusModal) return;
    dom.statusModal.hidden = false;
    if (dom.summaryShareBtn) {
      dom.summaryShareBtn.hidden = !(navigator && typeof navigator.share === 'function');
    }
    fetchSummary();
  }

  function closeStatusModal() {
    if (!dom.statusModal) return;
    dom.statusModal.hidden = true;
  }

  async function fetchSummary() {
    if (!dom.summaryBody) return;
    state.summaryLoading = true;
    state.summaryError = null;
    if (dom.summaryRefreshBtn) dom.summaryRefreshBtn.disabled = true;
    renderSummary();
    try {
      let url = `./api/v1/summary?limit=${encodeURIComponent(state.summaryLimit)}`;
      if (state.summaryProject) {
        url += `&project=${encodeURIComponent(state.summaryProject)}`;
      }
      const res = await apiGet(url);
      state.summaryReport = res || null;
      state.summaryError = null;
    } catch (err) {
      state.summaryError = err.message || 'Failed to collect summary';
      showToast(`Status summary failed: ${state.summaryError}`, true);
    } finally {
      state.summaryLoading = false;
      if (dom.summaryRefreshBtn) dom.summaryRefreshBtn.disabled = false;
      renderSummary();
    }
  }

  function renderSummarySection(title, items, renderItem) {
    const sec = el('section', 'summary-section');
    const hdr = el('div', 'summary-section-header');
    hdr.appendChild(el('h3', 'summary-section-title', title));
    hdr.appendChild(el('span', 'badge', String(items.length)));
    sec.appendChild(hdr);
    if (items.length === 0) {
      sec.appendChild(el('p', 'summary-empty', 'None'));
      return sec;
    }
    const ul = el('ul', 'summary-list');
    for (const item of items) {
      ul.appendChild(renderItem(item));
    }
    sec.appendChild(ul);
    return sec;
  }

  function renderSummary() {
    if (!dom.summaryBody) return;
    clearNode(dom.summaryBody);

    if (state.summaryLoading && !state.summaryReport) {
      if (dom.summaryMeta) dom.summaryMeta.textContent = 'Collecting status summary…';
      dom.summaryBody.appendChild(el('div', 'stats-empty', 'Gathering shipped, in-flight, and up-next items…'));
      return;
    }
    if (state.summaryError && !state.summaryReport) {
      if (dom.summaryMeta) dom.summaryMeta.textContent = 'Summary unavailable';
      dom.summaryBody.appendChild(el('div', 'stats-empty', state.summaryError));
      return;
    }
    const rep = state.summaryReport;
    if (!rep) {
      if (dom.summaryMeta) dom.summaryMeta.textContent = '';
      return;
    }

    if (dom.summaryMeta) {
      const parts = [rep.mode === 'project' && rep.project ? `Project: ${rep.project}` : (rep.repos && rep.repos[0] ? rep.repos[0] : 'Workspace')];
      if (Array.isArray(rep.repos)) parts.push(`Repos: ${rep.repos.length}`);
      if (rep.generated_at) parts.push(`Updated ${new Date(rep.generated_at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`);
      dom.summaryMeta.textContent = parts.join(' · ');
    }

    const shipped = Array.isArray(rep.shipped) ? rep.shipped : [];
    dom.summaryBody.appendChild(renderSummarySection('Shipped', shipped, (item) => {
      const li = el('li', 'summary-item');
      const ref = item.kind === 'release' ? (item.tag || 'release') : `#${item.number}`;
      li.appendChild(el('span', 'pill pill-live', item.kind || 'pr'));
      li.appendChild(document.createTextNode(` ${ref} ${item.title || ''}`));
      return li;
    }));

    const inf = rep.in_flight || {};
    const inFlightRows = [];
    for (const iss of (inf.issues || [])) inFlightRows.push({ kind: 'issue', label: `#${iss.number} ${iss.title}` });
    for (const pr of (inf.prs || [])) inFlightRows.push({ kind: 'pr', label: `#${pr.number} ${pr.title}` });
    for (const sess of (inf.sessions || [])) inFlightRows.push({ kind: 'session', label: `${sess.session} (${sess.state}, ${sess.workers}w)` });
    dom.summaryBody.appendChild(renderSummarySection('In Flight', inFlightRows, (row) => {
      const li = el('li', 'summary-item');
      li.appendChild(el('span', 'pill pill-subtle', row.kind));
      li.appendChild(document.createTextNode(` ${row.label}`));
      return li;
    }));

    const upNext = Array.isArray(rep.up_next) ? rep.up_next : [];
    dom.summaryBody.appendChild(renderSummarySection('Up Next', upNext, (item) => {
      const li = el('li', 'summary-item');
      if (item.priority) li.appendChild(el('span', 'pill pill-warn', item.priority));
      li.appendChild(document.createTextNode(` #${item.number} ${item.title || ''}`));
      return li;
    }));
  }

  function getSummaryCopyText() {
    if (!state.summaryReport) return '';
    return state.summaryFormat === 'text'
      ? (state.summaryReport.text || '')
      : (state.summaryReport.markdown || state.summaryReport.text || '');
  }

  async function copySummaryToClipboard() {
    const content = getSummaryCopyText();
    if (!content) {
      showToast('Nothing to copy yet', true);
      return;
    }
    let copied = false;
    if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
      try {
        await navigator.clipboard.writeText(content);
        copied = true;
      } catch (_err) {
        copied = false;
      }
    }
    if (!copied) {
      const ta = document.createElement('textarea');
      ta.value = content;
      ta.setAttribute('readonly', '');
      ta.className = 'sr-only';
      document.body.appendChild(ta);
      ta.select();
      try {
        copied = document.execCommand('copy');
      } catch (_err) {
        copied = false;
      }
      document.body.removeChild(ta);
    }
    if (copied && dom.summaryCopyBtn) {
      const prev = dom.summaryCopyBtn.textContent;
      dom.summaryCopyBtn.textContent = 'Copied!';
      showToast('Status update copied to clipboard');
      window.setTimeout(() => {
        if (dom.summaryCopyBtn) dom.summaryCopyBtn.textContent = prev;
      }, 2000);
    } else {
      showToast('Unable to copy to clipboard', true);
    }
  }

  async function shareSummary() {
    const content = getSummaryCopyText();
    if (!content || !navigator.share) return;
    try {
      await navigator.share({ title: 'BorderSquirrel Status Update', text: content });
    } catch (err) {
      if (err && err.name !== 'AbortError') {
        showToast(`Share failed: ${err.message}`, true);
      }
    }
  }

  function bindEvents() {
    dom.settingsToggle.addEventListener('click', () => {
      setSettingsOpen(dom.settingsPanel.hidden);
    });
    if (dom.settingsCloseBtn) {
      dom.settingsCloseBtn.addEventListener('click', () => setSettingsOpen(false));
    }

    dom.enablePushBtn.addEventListener('click', handleEnablePushClick);
    dom.disablePushBtn.addEventListener('click', handleDisablePushClick);
    if (dom.testPushBtn) {
      dom.testPushBtn.addEventListener('click', handleTestPushClick);
    }
    if (dom.registerBiometricBtn) {
      dom.registerBiometricBtn.addEventListener('click', handleRegisterBiometricClick);
    }

    dom.fleetRefreshBtn.addEventListener('click', fetchFleet);
    if (dom.statsRefreshBtn) {
      dom.statsRefreshBtn.addEventListener('click', fetchStats);
    }
    if (dom.desktopStatsToggle) {
      dom.desktopStatsToggle.addEventListener('click', () => {
        if (state.activeTab === 'stats') {
          setActiveTab(state.lastNonStatsTab || 'inbox');
        } else {
          setActiveTab('stats');
        }
      });
    }
    if (dom.desktopGovernanceToggle) {
      dom.desktopGovernanceToggle.addEventListener('click', () => {
        if (state.activeTab === 'governance') {
          setActiveTab(state.lastNonStatsTab || 'inbox');
        } else {
          setActiveTab('governance');
        }
      });
    }
    if (dom.desktopKanbanToggle) {
      dom.desktopKanbanToggle.addEventListener('click', () => {
        if (state.activeTab === 'kanban') {
          setActiveTab(state.lastNonStatsTab || 'inbox');
        } else {
          setActiveTab('kanban');
        }
      });
    }
    if (dom.govRefreshBtn) {
      dom.govRefreshBtn.addEventListener('click', fetchGovernance);
    }
    if (dom.govRepoSelect) {
      dom.govRepoSelect.addEventListener('change', () => {
        state.govRepo = dom.govRepoSelect.value || '';
        fetchGovernance();
      });
    }
    for (const btn of dom.govTypeBtns) {
      btn.addEventListener('click', () => setGovernanceType(btn.dataset.govType || ''));
    }
    if (dom.govStatusSelect) {
      dom.govStatusSelect.addEventListener('change', () => {
        state.govStatus = dom.govStatusSelect.value || '';
        fetchGovernance();
      });
    }
    if (dom.govInferredOnly) {
      dom.govInferredOnly.addEventListener('change', () => {
        state.govInferredOnly = Boolean(dom.govInferredOnly.checked);
        fetchGovernance();
      });
    }
    if (dom.govBackBtn) {
      dom.govBackBtn.addEventListener('click', closeGovernanceDoc);
    }
    for (const btn of dom.statsScopeBtns) {
      btn.addEventListener('click', () => setStatsScope(btn.dataset.statsScope));
    }
    for (const btn of dom.statsSinceBtns) {
      btn.addEventListener('click', () => setStatsSince(btn.dataset.statsSince));
    }
    if (dom.statsProjectSelect) {
      dom.statsProjectSelect.addEventListener('change', () => {
        state.statsProject = dom.statsProjectSelect.value || '';
        fetchStats();
      });
    }
    if (dom.statusUpdateBtn) {
      dom.statusUpdateBtn.addEventListener('click', openStatusModal);
    }
    if (dom.statusModalCloseBtn) {
      dom.statusModalCloseBtn.addEventListener('click', closeStatusModal);
    }
    if (dom.statusModalBackdrop) {
      dom.statusModalBackdrop.addEventListener('click', closeStatusModal);
    }
    if (dom.summaryRefreshBtn) {
      dom.summaryRefreshBtn.addEventListener('click', fetchSummary);
    }
    if (dom.summaryProjectSelect) {
      dom.summaryProjectSelect.addEventListener('change', () => {
        state.summaryProject = dom.summaryProjectSelect.value || '';
        fetchSummary();
      });
    }
    if (dom.summaryLimitSelect) {
      dom.summaryLimitSelect.addEventListener('change', () => {
        state.summaryLimit = Number(dom.summaryLimitSelect.value) || 10;
        fetchSummary();
      });
    }
    for (const btn of dom.summaryFormatBtns) {
      btn.addEventListener('click', () => {
        state.summaryFormat = btn.dataset.summaryFormat || 'markdown';
        for (const b of dom.summaryFormatBtns) {
          const active = b === btn;
          b.classList.toggle('is-active', active);
          b.setAttribute('aria-selected', String(active));
        }
      });
    }
    if (dom.summaryCopyBtn) {
      dom.summaryCopyBtn.addEventListener('click', copySummaryToClipboard);
    }
    if (dom.summaryShareBtn) {
      dom.summaryShareBtn.addEventListener('click', shareSummary);
    }

    for (const btn of dom.navButtons) {
      btn.addEventListener('click', () => setActiveTab(btn.dataset.tab));
    }

    dom.detailBrowseBtn.addEventListener('click', () => setDetailMode('browse'));
    dom.detailChatBtn.addEventListener('click', () => setDetailMode('chat'));

    dom.sessionSelect.addEventListener('change', () => {
      const val = dom.sessionSelect.value;
      if (!val) {
        return;
      }
      const slash = val.indexOf('/');
      if (slash > 0) {
        selectSession(val.slice(0, slash), val.slice(slash + 1));
      }
    });

    dom.browseBackBtn.addEventListener('click', () => {
      state.activeDoc = null;
      renderBrowseQuickPills();
      dom.browseViewer.hidden = true;
      dom.browseList.hidden = false;
    });

    dom.chatForm.addEventListener('submit', async (ev) => {
      ev.preventDefault();
      const text = dom.chatInput.value.trim();
      if (!text || !state.selectedHost || !state.selectedSession) {
        return;
      }
      const targetHost = state.selectedHost;
      const targetSession = state.selectedSession;
      const msgID = generateMsgID();
      const optimistic = {
        id: msgID,
        source: 'web',
        host: targetHost,
        session: targetSession,
        from: state.identityLogin || 'You',
        to: targetSession,
        text,
        timestamp: new Date().toISOString(),
        status: 'sending',
      };
      state.optimisticChatById.set(msgID, optimistic);
      dom.chatInput.value = '';
      renderChatFeed(true);

      dom.chatSendBtn.disabled = true;
      try {
        const host = encodeURIComponent(targetHost);
        const session = encodeURIComponent(targetSession);
        const res = await apiPost(`./api/v1/sessions/${host}/${session}/chat`, {
          msg_id: msgID,
          text,
        });
        optimistic.status = 'sent';
        if (res && res.sent_at) {
          optimistic.timestamp = res.sent_at;
        }
        renderChatFeed(true);
        await loadChatHistory();
        startChatPoll();
      } catch (err) {
        optimistic.status = 'failed';
        renderChatFeed();
        showToast(`Send failed: ${err.message}`, true);
      } finally {
        dom.chatSendBtn.disabled = false;
      }
    });

    dom.chatInput.addEventListener('keydown', (ev) => {
      if (ev.key === 'Enter' && !ev.shiftKey) {
        ev.preventDefault();
        dom.chatForm.requestSubmit();
      }
    });

    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible') {
        fetchApprovals();
        fetchFleet();
        if (state.activeTab === 'stats') {
          fetchStats();
        }
        if (isChatActive()) {
          loadChatHistory();
        }
      }
    });

    window.addEventListener('pageshow', () => {
      fetchApprovals();
      fetchFleet();
    });

    window.addEventListener('online', () => {
      fetchApprovals();
      fetchFleet();
    });

    if ('serviceWorker' in navigator) {
      navigator.serviceWorker.addEventListener('message', (ev) => {
        if (ev.data && ev.data.type === 'bsq.navigate' && ev.data.url) {
          window.history.replaceState(null, '', ev.data.url);
          applyDeepLink();
          renderInbox();
        }
      });
    }
  }

  function cacheDOM() {
    dom.shell = document.querySelector('.app-shell');
    dom.ssePill = document.getElementById('sse-pill');
    dom.identityLabel = document.getElementById('settings-identity');
    dom.settingsToggle = document.getElementById('settings-toggle');
    dom.settingsCloseBtn = document.getElementById('settings-close-btn');
    dom.settingsPanel = document.getElementById('settings');
    dom.iosBanner = document.getElementById('ios-install-banner');
    dom.enablePushBtn = document.getElementById('enable-push-btn');
    dom.disablePushBtn = document.getElementById('disable-push-btn');
    dom.pushStatusText = document.getElementById('push-status-text');
    dom.testPushBtn = document.getElementById('test-push-btn');
    dom.testPushStatus = document.getElementById('test-push-status');
    dom.registerBiometricBtn = document.getElementById('register-biometric-btn');
    dom.inboxCount = document.getElementById('inbox-count');
    dom.navInboxBadge = document.getElementById('nav-inbox-badge');
    dom.inboxPending = document.getElementById('inbox-pending');
    dom.inboxHistoryWrap = document.getElementById('inbox-history-wrap');
    dom.historyCount = document.getElementById('history-count');
    dom.inboxHistory = document.getElementById('inbox-history');
    dom.fleetRefreshBtn = document.getElementById('fleet-refresh-btn');
    dom.mqStrip = document.getElementById('mq-strip');
    dom.fleetHosts = document.getElementById('fleet-hosts');
    dom.sessionSelect = document.getElementById('session-select');
    dom.detailBrowseBtn = document.getElementById('detail-mode-browse');
    dom.detailChatBtn = document.getElementById('detail-mode-chat');
    dom.panelBrowse = document.getElementById('panel-browse');
    dom.panelChat = document.getElementById('panel-chat');
    dom.browseQuickPills = document.getElementById('browse-quick-pills');
    dom.browseList = document.getElementById('browse-list');
    dom.browseViewer = document.getElementById('browse-viewer');
    dom.browseBackBtn = document.getElementById('browse-back-btn');
    dom.browseDocPath = document.getElementById('browse-doc-path');
    dom.browseDocBody = document.getElementById('browse-doc-body');
    dom.chatFeed = document.getElementById('chat-feed');
    dom.chatForm = document.getElementById('chat-form');
    dom.chatInput = document.getElementById('chat-input');
    dom.chatSendBtn = document.getElementById('chat-send-btn');
    dom.navButtons = Array.from(document.querySelectorAll('.nav-btn'));
    dom.desktopKanbanToggle = document.getElementById('desktop-kanban-toggle');
    dom.desktopGovernanceToggle = document.getElementById('desktop-governance-toggle');
    dom.desktopStatsToggle = document.getElementById('desktop-stats-toggle');
    dom.govCount = document.getElementById('gov-count');
    dom.govRefreshBtn = document.getElementById('gov-refresh-btn');
    dom.govRepoSelect = document.getElementById('gov-repo-select');
    dom.govTypeBtns = Array.from(document.querySelectorAll('[data-gov-type]'));
    dom.govStatusSelect = document.getElementById('gov-status-select');
    dom.govInferredOnly = document.getElementById('gov-inferred-only');
    dom.govWarnings = document.getElementById('gov-warnings');
    dom.govList = document.getElementById('gov-list');
    dom.govViewer = document.getElementById('gov-viewer');
    dom.govBackBtn = document.getElementById('gov-back-btn');
    dom.govDocPath = document.getElementById('gov-doc-path');
    dom.govDocMeta = document.getElementById('gov-doc-meta');
    dom.govDocBody = document.getElementById('gov-doc-body');
    dom.statusUpdateBtn = document.getElementById('status-update-btn');
    dom.statsRefreshBtn = document.getElementById('stats-refresh-btn');
    dom.statsScopeBtns = Array.from(document.querySelectorAll('[data-stats-scope]'));
    dom.statsSinceBtns = Array.from(document.querySelectorAll('[data-stats-since]'));
    dom.statsProjectSelect = document.getElementById('stats-project-select');
    dom.statsMeta = document.getElementById('stats-meta');
    dom.statsWarnings = document.getElementById('stats-warnings');
    dom.statsKpis = document.getElementById('stats-kpis');
    dom.statsRollups = document.getElementById('stats-rollups');
    dom.statusModal = document.getElementById('status-modal');
    dom.statusModalBackdrop = document.getElementById('status-modal-backdrop');
    dom.statusModalCloseBtn = document.getElementById('status-modal-close-btn');
    dom.summaryRefreshBtn = document.getElementById('summary-refresh-btn');
    dom.summaryProjectSelect = document.getElementById('summary-project-select');
    dom.summaryLimitSelect = document.getElementById('summary-limit-select');
    dom.summaryFormatBtns = Array.from(document.querySelectorAll('[data-summary-format]'));
    dom.summaryMeta = document.getElementById('summary-meta');
    dom.summaryBody = document.getElementById('summary-body');
    dom.summaryCopyBtn = document.getElementById('summary-copy-btn');
    dom.summaryShareBtn = document.getElementById('summary-share-btn');
    dom.toastRegion = document.getElementById('toast-region');
  }

  async function initBiometric() {
    if (!dom.settingsPanel) return;
    let row = document.getElementById('biometric-settings-row');
    if (!row) {
      row = el('div', 'settings-row');
      row.id = 'biometric-settings-row';
      const info = el('div', 'settings-info');
      info.appendChild(el('h2', 'settings-title', 'Biometric Approval Gate'));
      const desc = el('p', 'settings-desc', 'Checking WebAuthn status...');
      desc.id = 'biometric-status-text';
      info.appendChild(desc);
      const controls = el('div', 'settings-controls');
      const btn = el('button', 'btn btn-primary', 'Register Face ID / Touch ID');
      btn.id = 'register-biometric-btn';
      btn.type = 'button';
      btn.addEventListener('click', handleRegisterBiometricClick);
      controls.appendChild(btn);
      row.appendChild(info);
      row.appendChild(controls);
      dom.settingsPanel.appendChild(row);
    }
    try {
      const status = await apiGet('./api/v1/webauthn/status');
      state.biometricMode = status.mode || 'off';
      const desc = document.getElementById('biometric-status-text');
      if (desc) {
        desc.textContent = `Mode: ${state.biometricMode} · Enrolled passkeys: ${status.credential_count || 0} (${status.rp_id || 'localhost'})`;
      }
      renderInbox();
    } catch (_err) {
      const desc = document.getElementById('biometric-status-text');
      if (desc) desc.textContent = 'WebAuthn status unavailable.';
    }
  }

  async function handleRegisterBiometricClick() {
    if (!window.PublicKeyCredential || !navigator.credentials) {
      showToast('WebAuthn is not supported in this browser', true);
      return;
    }
    try {
      const opts = await apiPost('./api/v1/webauthn/register/begin', {});
      const publicKey = Object.assign({}, opts, {
        challenge: base64UrlToUint8Array(opts.challenge),
        user: Object.assign({}, opts.user, { id: base64UrlToUint8Array(opts.user.id) }),
      });
      const cred = await navigator.credentials.create({ publicKey });
      if (!cred || !cred.response || typeof cred.response.getPublicKey !== 'function') {
        throw new Error('Browser does not expose getPublicKey()');
      }
      const spki = cred.response.getPublicKey();
      const alg = cred.response.getPublicKeyAlgorithm();
      const authData = cred.response.getAuthenticatorData();
      await apiPost('./api/v1/webauthn/register/finish', {
        credential_id: arrayBufferToBase64Url(cred.rawId),
        spki_der_b64: arrayBufferToBase64Url(spki),
        algorithm: alg,
        client_data_json_b64: arrayBufferToBase64Url(cred.response.clientDataJSON),
        auth_data_b64: arrayBufferToBase64Url(authData),
        label: 'Browser Passkey',
      });
      showToast('Face ID / Touch ID passkey enrolled');
      await initBiometric();
    } catch (err) {
      showToast(`Passkey registration failed: ${err.message}`, true);
    }
  }

  function init() {
    cacheDOM();
    applyDeepLink();
    bindEvents();
    initPush();
    initBiometric();
    fetchHealth();
    fetchApprovals();
    fetchFleet();
    connectSSE();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
