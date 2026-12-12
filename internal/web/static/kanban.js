/* BorderSquirrel Centralised 6-Column Kanban Project Board */
(() => {
  'use strict';

  const REFRESH_DEBOUNCE_MS = 4000;
  const DEFAULT_COLUMNS = [
    { id: 'current_version', title: 'Current Version', count: 0, cards: [] },
    { id: 'queued', title: 'Queued', count: 0, cards: [] },
    { id: 'in_flight', title: 'In-Flight', count: 0, cards: [] },
    { id: 'in_qa', title: 'In QA', count: 0, cards: [] },
    { id: 'merged', title: 'Merged', count: 0, cards: [] },
    { id: 'released', title: 'Released', count: 0, cards: [] },
  ];

  const kState = {
    sessionFilter: '',
    activeColId: 'in_flight',
    board: null,
    loading: false,
    error: '',
    lastFetchAt: 0,
    requestSeq: 0,
    debounceTimer: null,
  };

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function safeExternalURL(raw) {
    const s = String(raw || '').trim();
    if (s.startsWith('https://') || s.startsWith('http://')) {
      return s;
    }
    return '';
  }

  function statusTone(status) {
    const s = String(status || '').toLowerCase();
    if (s === 'up_to_date' || s === 'ci_passing' || s === 'merged' || s === 'released' || s === 'ready') {
      return 'is-good';
    }
    if (s === 'behind' || s === 'waiting' || s === 'prerelease' || s === 'draft') {
      return 'is-warn';
    }
    if (s === 'ci_failing' || s === 'stalled' || s === 'blocked') {
      return 'is-bad';
    }
    if (s === 'working' || s === 'active' || s === 'dispatched' || s === 'in_qa' || s === 'ahead') {
      return 'is-active';
    }
    return '';
  }

  function shortRepo(repo) {
    const s = String(repo || '').trim();
    const idx = s.indexOf('/');
    return idx >= 0 ? s.slice(idx + 1) : s;
  }

  function safeTransitionName(id) {
    return 'kc-' + String(id || '').replace(/[^a-zA-Z0-9_-]/g, '-');
  }

  function runWithViewTransition(fn) {
    const reduced = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (!reduced && typeof document.startViewTransition === 'function') {
      try {
        const vt = document.startViewTransition(fn);
        vt?.ready?.catch(() => {});
        vt?.finished?.catch(() => {});
        vt?.updateCallbackDone?.catch(() => {});
        return;
      } catch (_err) {
        // Fall back to direct DOM update.
      }
    }
    fn();
  }

  function isKanbanVisible() {
    const shell = document.querySelector('.app-shell');
    return Boolean(shell && shell.dataset.activeTab === 'kanban');
  }

  function renderSessionFilters(sessions) {
    const host = document.getElementById('kanban-session-filters');
    if (!host) return;
    host.replaceChildren();

    const makePill = (label, value) => {
      const active = kState.sessionFilter === value;
      const btn = el('button', `kanban-filter-pill${active ? ' is-active' : ''}`, label);
      btn.type = 'button';
      btn.setAttribute('role', 'tab');
      btn.setAttribute('aria-selected', String(active));
      btn.addEventListener('click', () => {
        if (kState.sessionFilter === value) return;
        kState.sessionFilter = value;
        fetchKanban(true);
      });
      return btn;
    };

    host.appendChild(makePill('All Sessions', ''));
    for (const s of sessions || []) {
      const name = String(s.session || '').trim();
      if (!name) continue;
      host.appendChild(makePill(name, name));
    }
  }

  function renderParityStrip(sessions) {
    const host = document.getElementById('kanban-parity-strip');
    if (!host) return;
    host.replaceChildren();

    const list = (sessions || []).filter((s) =>
      !kState.sessionFilter || String(s.session || '').toLowerCase() === kState.sessionFilter.toLowerCase()
    );
    if (list.length === 0) {
      host.hidden = true;
      return;
    }
    host.hidden = false;
    for (const s of list) {
      const parity = String(s.parity || 'unknown');
      const chip = el('span', `kanban-parity-chip is-${parity}`);
      chip.appendChild(el('span', null, s.session));
      const installed = s.installed_version || '—';
      const latest = s.latest_version || '—';
      const verText = installed === latest && installed !== '—'
        ? installed
        : `${installed} → ${latest}`;
      chip.appendChild(el('span', 'kanban-parity-ver', verText));
      host.appendChild(chip);
    }
  }

  function openDetailDialog(card) {
    const dialog = document.getElementById('kanban-detail-dialog');
    if (!dialog) return;

    const refEl = document.getElementById('kanban-dialog-ref');
    const titleEl = document.getElementById('kanban-dialog-title');
    const metaEl = document.getElementById('kanban-dialog-meta');
    const bodyEl = document.getElementById('kanban-dialog-body');
    if (!refEl || !titleEl || !metaEl || !bodyEl) return;

    refEl.textContent = card.ref || card.id;
    titleEl.textContent = card.title || '';
    metaEl.replaceChildren();

    if (card.status) {
      metaEl.appendChild(el('span', `kanban-status-pill ${statusTone(card.status)}`, card.status));
    }
    if (card.session) {
      metaEl.appendChild(el('span', 'kanban-meta-badge', `session: ${card.session}`));
    }
    if (card.repo) {
      metaEl.appendChild(el('span', 'kanban-meta-badge', card.repo));
    }
    if (card.role) {
      metaEl.appendChild(el('span', 'kanban-meta-badge', card.role));
    }

    bodyEl.replaceChildren();
    const d = card.details || {};
    if (d.branch) {
      bodyEl.appendChild(el('div', null, `Branch: ${d.branch}`));
    }
    if (d.changed_files || d.additions || d.deletions) {
      bodyEl.appendChild(el('div', null, `Diff: +${d.additions || 0} / -${d.deletions || 0} across ${d.changed_files || 0} files`));
    }
    if (Array.isArray(d.commits) && d.commits.length > 0) {
      bodyEl.appendChild(el('div', null, `Head commit: ${d.commits.join(', ')}`));
    }
    if (Array.isArray(d.labels) && d.labels.length > 0) {
      bodyEl.appendChild(el('div', null, `Labels: ${d.labels.join(', ')}`));
    }
    if (d.summary) {
      const sec = el('div');
      sec.appendChild(el('h4', 'kanban-dialog-section-title', 'Summary'));
      sec.appendChild(el('p', null, d.summary));
      bodyEl.appendChild(sec);
    }
    if (Array.isArray(d.checks) && d.checks.length > 0) {
      const sec = el('div');
      sec.appendChild(el('h4', 'kanban-dialog-section-title', 'Checks'));
      const list = el('div', 'kanban-checks-list');
      for (const chk of d.checks) {
        const row = el('div', 'kanban-check-row');
        row.appendChild(el('span', null, chk.name));
        const verdict = chk.conclusion || chk.status || 'pending';
        row.appendChild(el('span', `kanban-status-pill ${statusTone(verdict)}`, verdict));
        list.appendChild(row);
      }
      sec.appendChild(list);
      bodyEl.appendChild(sec);
    }
    if (d.updated_at) {
      const dt = new Date(d.updated_at);
      if (!Number.isNaN(dt.getTime())) {
        bodyEl.appendChild(el('div', null, `Updated: ${dt.toLocaleString()}`));
      }
    }
    const href = safeExternalURL(d.url);
    if (href) {
      const link = el('a', 'kanban-dialog-link', 'Open on GitHub →');
      link.href = href;
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
      bodyEl.appendChild(link);
    }

    if (typeof dialog.showModal === 'function') {
      if (!dialog.open) dialog.showModal();
    } else {
      dialog.setAttribute('open', '');
    }
  }

  function hasDetailsContent(card) {
    const d = card.details;
    if (!d) return false;
    return Boolean(
      d.summary ||
      d.branch ||
      d.url ||
      (Array.isArray(d.checks) && d.checks.length > 0) ||
      (Array.isArray(d.labels) && d.labels.length > 0) ||
      d.changed_files
    );
  }

  function buildCard(card) {
    const article = el('article', 'kanban-card');
    article.dataset.cardId = card.id || '';
    if (card.id) {
      article.style.viewTransitionName = safeTransitionName(card.id);
    }

    const top = el('div', 'kanban-card-top');
    top.appendChild(el('span', 'kanban-ref-pill', card.ref || card.role || 'item'));
    top.appendChild(el('span', `kanban-status-pill ${statusTone(card.status)}`, card.status || 'open'));
    article.appendChild(top);

    article.appendChild(el('h3', 'kanban-card-title', card.title || 'Untitled'));

    const meta = el('div', 'kanban-card-meta');
    if (card.session) {
      meta.appendChild(el('span', 'kanban-meta-badge', card.session));
    }
    if (card.repo) {
      meta.appendChild(el('span', 'kanban-meta-badge', shortRepo(card.repo)));
    }
    if (card.role) {
      meta.appendChild(el('span', 'kanban-meta-badge', card.role));
    }
    article.appendChild(meta);

    if (hasDetailsContent(card)) {
      const actions = el('div', 'kanban-card-actions');
      const d = card.details || {};
      const fold = el('details', 'kanban-card-fold');
      fold.appendChild(el('summary', 'kanban-card-fold-summary', 'Details'));
      const foldBody = el('div', 'kanban-card-fold-body');
      if (d.branch) foldBody.appendChild(el('div', null, `Branch: ${d.branch}`));
      if (d.summary) foldBody.appendChild(el('div', null, d.summary));
      if (Array.isArray(d.checks) && d.checks.length > 0) {
        foldBody.appendChild(el('div', null, `Checks: ${d.checks.length} recorded`));
      }
      fold.appendChild(foldBody);
      actions.appendChild(fold);

      const modalBtn = el('button', 'kanban-detail-btn', 'Inspect');
      modalBtn.type = 'button';
      modalBtn.addEventListener('click', () => openDetailDialog(card));
      actions.appendChild(modalBtn);

      article.appendChild(actions);
    }

    return article;
  }

  function renderBoard(data) {
    const boardEl = document.getElementById('kanban-board');
    const tabsEl = document.getElementById('kanban-col-tabs');
    const totalEl = document.getElementById('kanban-total-badge');
    const updatedEl = document.getElementById('kanban-updated-at');
    const warnEl = document.getElementById('kanban-warnings');
    if (!boardEl || !tabsEl) return;

    const columns = Array.isArray(data?.columns) && data.columns.length > 0
      ? data.columns
      : DEFAULT_COLUMNS;
    const sessions = Array.isArray(data?.sessions) ? data.sessions : [];

    renderSessionFilters(sessions);
    renderParityStrip(sessions);

    let totalCards = 0;
    for (const col of columns) {
      totalCards += Number(col.count || (col.cards ? col.cards.length : 0));
    }
    if (totalEl) totalEl.textContent = String(totalCards);

    if (updatedEl && data?.generated_at) {
      const dt = new Date(data.generated_at);
      if (!Number.isNaN(dt.getTime())) {
        updatedEl.textContent = dt.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
      }
    }

    if (warnEl) {
      const warnings = Array.isArray(data?.warnings) ? data.warnings : [];
      if (kState.error) {
        warnEl.textContent = kState.error;
        warnEl.hidden = false;
      } else if (warnings.length > 0) {
        warnEl.textContent = warnings[0] + (warnings.length > 1 ? ` (+${warnings.length - 1} more)` : '');
        warnEl.hidden = false;
      } else {
        warnEl.textContent = '';
        warnEl.hidden = true;
      }
    }

    if (!columns.some((c) => c.id === kState.activeColId)) {
      kState.activeColId = columns[0].id;
    }

    const applyDOM = () => {
      tabsEl.replaceChildren();
      boardEl.replaceChildren();

      for (const col of columns) {
        const cards = Array.isArray(col.cards) ? col.cards : [];
        const count = Number.isFinite(col.count) ? col.count : cards.length;
        const isActive = col.id === kState.activeColId;

        const tabBtn = el('button', `kanban-col-tab${isActive ? ' is-active' : ''}`);
        tabBtn.type = 'button';
        tabBtn.setAttribute('role', 'tab');
        tabBtn.setAttribute('aria-selected', String(isActive));
        tabBtn.appendChild(el('span', null, col.title));
        tabBtn.appendChild(el('span', 'kanban-col-tab-count', String(count)));
        tabBtn.addEventListener('click', () => {
          kState.activeColId = col.id;
          renderBoard(kState.board);
        });
        tabsEl.appendChild(tabBtn);

        const colSec = el('section', `kanban-column${isActive ? ' is-mobile-active' : ''}`);
        colSec.dataset.columnId = col.id;

        const hdr = el('header', 'kanban-col-header');
        hdr.appendChild(el('h3', 'kanban-col-title', col.title));
        hdr.appendChild(el('span', 'kanban-col-count', String(count)));
        colSec.appendChild(hdr);

        const cardsWrap = el('div', 'kanban-col-cards');
        if (cards.length === 0) {
          cardsWrap.appendChild(el('div', 'kanban-empty-col', 'No items'));
        } else {
          for (const card of cards) {
            cardsWrap.appendChild(buildCard(card));
          }
        }
        colSec.appendChild(cardsWrap);
        boardEl.appendChild(colSec);
      }
    };

    runWithViewTransition(applyDOM);
  }

  async function fetchKanban(immediate) {
    if (!immediate && kState.loading) return;
    const seq = ++kState.requestSeq;
    kState.loading = true;
    kState.error = '';

    const params = new URLSearchParams();
    if (kState.sessionFilter) {
      params.set('session', kState.sessionFilter);
    }
    const qs = params.toString();
    const url = `./api/v1/kanban${qs ? `?${qs}` : ''}`;

    try {
      const resp = await fetch(url, { headers: { Accept: 'application/json' }, cache: 'no-store' });
      if (!resp.ok) {
        throw new Error(`HTTP ${resp.status}`);
      }
      const data = await resp.json();
      if (seq !== kState.requestSeq) return;
      kState.board = data;
      kState.lastFetchAt = Date.now();
      renderBoard(data);
    } catch (err) {
      if (seq !== kState.requestSeq) return;
      kState.error = err?.message ? `Kanban refresh failed: ${err.message}` : 'Kanban refresh failed';
      renderBoard(kState.board || { columns: DEFAULT_COLUMNS, sessions: [] });
    } finally {
      if (seq === kState.requestSeq) {
        kState.loading = false;
      }
    }
  }

  function scheduleDebouncedRefresh() {
    if (!isKanbanVisible()) return;
    const elapsed = Date.now() - kState.lastFetchAt;
    if (elapsed >= REFRESH_DEBOUNCE_MS) {
      fetchKanban(false);
      return;
    }
    if (kState.debounceTimer) return;
    kState.debounceTimer = window.setTimeout(() => {
      kState.debounceTimer = null;
      if (isKanbanVisible()) {
        fetchKanban(false);
      }
    }, REFRESH_DEBOUNCE_MS - elapsed);
  }

  function initKanban() {
    const refreshBtn = document.getElementById('kanban-refresh-btn');
    if (refreshBtn) {
      refreshBtn.addEventListener('click', () => fetchKanban(true));
    }

    const dialog = document.getElementById('kanban-detail-dialog');
    const closeBtn = document.getElementById('kanban-dialog-close');
    if (dialog && closeBtn) {
      closeBtn.addEventListener('click', () => {
        if (typeof dialog.close === 'function') dialog.close();
        else dialog.removeAttribute('open');
      });
      dialog.addEventListener('click', (ev) => {
        if (ev.target === dialog) {
          if (typeof dialog.close === 'function') dialog.close();
          else dialog.removeAttribute('open');
        }
      });
    }

    window.bsqKanbanActivate = () => {
      if (!kState.board) {
        renderBoard({ columns: DEFAULT_COLUMNS, sessions: [] });
      }
      fetchKanban(true);
    };

    window.bsqKanbanOnFleetTick = () => {
      scheduleDebouncedRefresh();
    };
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', initKanban);
  } else {
    initKanban();
  }
})();
