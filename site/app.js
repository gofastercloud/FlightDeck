// Conditional Popover API polyfill for older browsers
if (!Object.hasOwn(HTMLElement.prototype, "popover")) {
  import("https://unpkg.com/@oddbird/popover-polyfill@latest/dist/popover.min.js").catch(() => {});
}

// Responsive navbar: switch between inline and popover based on natural row width
const header = document.getElementById("site-header");
const headerInner = header?.querySelector(".header-inner");
const siteMenu = document.getElementById("site-menu");

let lastCollapsedWidth = 0;

function updateNavLayout(force = false) {
  if (!header || !headerInner || !siteMenu) return;

  const currentWidth = header.clientWidth;
  const isWide = header.classList.contains("is-wide");
  if (!force && !isWide && currentWidth <= lastCollapsedWidth) return;

  const wasOpen = !isWide && siteMenu.matches(":popover-open");
  header.classList.add("is-measuring");
  header.classList.add("is-wide");
  siteMenu.removeAttribute("popover");

  const fitsInline = headerInner.scrollWidth <= headerInner.clientWidth;
  if (!fitsInline) {
    header.classList.remove("is-wide");
    siteMenu.setAttribute("popover", "auto");
    lastCollapsedWidth = currentWidth;
    if (wasOpen && typeof siteMenu.showPopover === "function") {
      try {
        siteMenu.showPopover();
      } catch {
        // ignore if unsupported
      }
    }
  } else {
    lastCollapsedWidth = 0;
  }

  requestAnimationFrame(() => header.classList.remove("is-measuring"));
}

if (header && headerInner && siteMenu) {
  updateNavLayout(true);
  const ro = new ResizeObserver(() => updateNavLayout(false));
  ro.observe(header);
  ro.observe(siteMenu);

  siteMenu.addEventListener("click", (event) => {
    if (event.target.closest("a") && siteMenu.hasAttribute("popover") && typeof siteMenu.hidePopover === "function") {
      try {
        siteMenu.hidePopover();
      } catch {
        // ignore
      }
    }
  });
}

// Header scrolled surface separation
function syncHeaderScroll() {
  if (!header) return;
  header.classList.toggle("is-scrolled", window.scrollY > 12);
}
syncHeaderScroll();
window.addEventListener("scroll", syncHeaderScroll, { passive: true });

// IntersectionObserver fallback for scroll-driven section reveals
if (
  !CSS.supports("(animation-timeline: view()) and (animation-range: entry)") &&
  matchMedia("(prefers-reduced-motion: no-preference)").matches
) {
  const reveals = document.querySelectorAll(".reveal");
  const io = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (entry.isIntersecting) {
          entry.target.classList.add("is-visible");
          io.unobserve(entry.target);
        }
      }
    },
    { threshold: 0.08 }
  );
  for (const el of reveals) {
    el.classList.add("io-ready");
    io.observe(el);
  }
}

// Cinema video chapter scrubber
const video = document.getElementById("demo-video");
const chapterBtns = Array.from(document.querySelectorAll(".chapter-btn"));

function syncActiveChapter(currentTime) {
  let activeIdx = 0;
  chapterBtns.forEach((btn, idx) => {
    const start = Number(btn.getAttribute("data-seek") || 0);
    if (currentTime >= start - 0.15) activeIdx = idx;
  });
  chapterBtns.forEach((btn, idx) => {
    btn.classList.toggle("is-active", idx === activeIdx);
  });
}

if (video && chapterBtns.length) {
  for (const btn of chapterBtns) {
    btn.addEventListener("click", () => {
      const seek = Number(btn.getAttribute("data-seek") || 0);
      video.currentTime = seek;
      video.play().catch(() => {});
      syncActiveChapter(seek);
    });
  }
  video.addEventListener("timeupdate", () => syncActiveChapter(video.currentTime));
}

// Interactive Retro Telemetry Filter Tabs
const retroTabs = Array.from(document.querySelectorAll("[data-retro-filter]"));
const retroRows = Array.from(document.querySelectorAll("#retro-tbody tr"));
const retroSummary = document.getElementById("retro-summary");

const RETRO_SUMMARIES = {
  all: "All 20 agents from run 095cd493: 0 compactions, 0 Chief of Staff repo edits, and 0 worktree leaks. 10 of 15 builders finished with zero errors.",
  worker: "15 isolated worktree builders: 59k median peak context (31k to 104k), 87.4% average cache hit rate, and 0 compactions. 10 finished with zero errors.",
  cto: "4 cleanly rotated CTOs across separate epics (cto through cto-4): 162k to 210k peak context, 93.8% average prompt cache hit rate, and 0 compactions.",
  chief: "Chief of Staff handled 60 turns and 15 shipped PRs at 87k peak context, 81% cache hit rate, 0 compactions, and 0 direct repository file edits."
};

function activateRetroTab(tab) {
  const filter = tab.getAttribute("data-retro-filter") || "all";
  for (const t of retroTabs) {
    t.setAttribute("aria-selected", String(t === tab));
  }
  for (const row of retroRows) {
    const role = row.getAttribute("data-role");
    row.hidden = filter !== "all" && role !== filter;
  }
  if (retroSummary && RETRO_SUMMARIES[filter]) {
    retroSummary.textContent = RETRO_SUMMARIES[filter];
  }
}

bindTabKeyboard(retroTabs, activateRetroTab);

// Merge policy & Escalation Card interactive switcher
const policyTabs = Array.from(document.querySelectorAll("[data-policy]"));
const policyDesc = document.getElementById("policy-desc");
const previewBannerText = document.getElementById("preview-banner-text");
const previewTag = document.getElementById("preview-tag");
const previewLines = document.getElementById("preview-lines");

const POLICY_DATA = {
  auto: {
    cmd: "flightdeck up --merge-policy auto",
    desc: "Default mode. The CTO verifies diffs and local tests, merges routine in-scope PRs automatically, and escalates security, breaking API, or infrastructure changes.",
    banner: "APPROVAL NEEDED: cto: PR #12 adds OAuth callback route (security review)",
    tag: "[escalate]",
    lines: [
      "<strong>Why this needs your approval:</strong> Security and auth route surface (<code>security/secrets</code>)",
      "<strong>Blast radius:</strong> PR #12, +184/-14 across 4 files in <code>internal/auth/</code>",
      "<strong>Verification status:</strong> <code>go vet ./...</code> + <code>go test -race -count=1 ./...</code> PASS (4.1s)",
      "<strong>Decision needed &amp; CTO recommendation:</strong> Review token scope and approve merge (recommended)"
    ]
  },
  "ci-green": {
    cmd: "flightdeck up --merge-policy ci-green",
    desc: "The CTO runs local checks and waits for GitHub Actions (gh pr checks) to pass before merging routine PRs. Security, breaking API, and infra changes still escalate to you.",
    banner: "APPROVAL NEEDED: cto: PR #4 failover thresholds (CI green)",
    tag: "[approval]",
    lines: [
      "<strong>Why this needs your approval:</strong> Production circuit-breaker trip threshold change (risk review)",
      "<strong>Blast radius:</strong> PR #4, +244/-12 across 3 files in <code>router/</code> and <code>chaos/</code>",
      "<strong>Verification status:</strong> <code>go vet ./...</code> + <code>go test -race -count=1 ./...</code> PASS (3.8s); GitHub CI green",
      "<strong>Decision needed &amp; CTO recommendation:</strong> Approve merge of PR #4 to <code>main</code> (recommended)"
    ]
  },
  "human-approval": {
    cmd: "flightdeck up --merge-policy human-approval",
    desc: "Strict gate. Builders work in parallel and the CTO verifies every diff and test suite, but every PR pauses with a four-line Escalation Card until you explicitly approve merge.",
    banner: "APPROVAL NEEDED: cto: PR #7 ready for human merge sign-off",
    tag: "[approval]",
    lines: [
      "<strong>Why this needs your approval:</strong> Active policy requires human sign-off (<code>merge-policy: human-approval</code>)",
      "<strong>Blast radius:</strong> PR #7, +218/-19 across 4 files in <code>internal/prs/</code>",
      "<strong>Verification status:</strong> <code>go vet ./...</code> + <code>go test -race -count=1 ./...</code> PASS (3.2s); CI green",
      "<strong>Decision needed &amp; CTO recommendation:</strong> Confirm merge of PR #7 to <code>main</code> (recommended)"
    ]
  }
};

function activatePolicyTab(tab) {
  const key = tab.getAttribute("data-policy") || "ci-green";
  const data = POLICY_DATA[key];
  if (!data) return;
  for (const t of policyTabs) {
    t.setAttribute("aria-selected", String(t === tab));
  }
  if (policyDesc) {
    policyDesc.innerHTML = `<strong><code>${data.cmd}</code></strong><p>${data.desc}</p>`;
  }
  if (previewBannerText) previewBannerText.textContent = data.banner;
  if (previewTag) previewTag.textContent = data.tag;
  if (previewLines) {
    previewLines.innerHTML = data.lines.map((line) => `<li>${line}</li>`).join("");
  }
}

bindTabKeyboard(policyTabs, activatePolicyTab);

// Quickstart backend toggle (agy | claude)
const qsTabs = Array.from(document.querySelectorAll("[data-qs-backend]"));
const QS_CONTENT = {
  agy: {
    d1: "Builds <code>~/.local/bin/flightdeck</code>, writes global CoS rules, and registers standard hooks in <code>~/.gemini/config/hooks.json</code>.",
    c1: "git clone https://github.com/gofastercloud/FlightDeck.git\ncd FlightDeck && ./install.sh",
    d2: "Confirms Rex, your <code>agy</code> binary, GitHub auth, hooks, and CoS rules are ready before you launch.",
    c2: "flightdeck doctor",
    d3: "Opens a persistent <code>FD-&lt;repo&gt;</code> session with live agent telemetry, clickable PRs, and automatic test runs.",
    c3: "flightdeck up ~/Code/my-project owner/my-project"
  },
  claude: {
    d1: "Configures <code>~/.claude/settings.json</code> with <code>CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1</code>, writes CoS rules, and links the Rex skill.",
    c1: "git clone https://github.com/gofastercloud/FlightDeck.git\ncd FlightDeck && ./install.sh\nflightdeck install --backend claude",
    d2: "Verifies Rex, Claude CLI with <code>--teammate-mode</code> Agent Teams support (zero subagent fallback), and GitHub auth.",
    c2: "flightdeck doctor --backend claude",
    d3: "Launches a persistent <code>FD-&lt;repo&gt;</code> workspace driven by Claude Code Agent Teams and local JSONL telemetry.",
    c3: "flightdeck up --backend claude ~/Code/my-project owner/my-project"
  }
};

function activateQsTab(tab) {
  const key = tab.getAttribute("data-qs-backend") || "agy";
  const cfg = QS_CONTENT[key];
  if (!cfg) return;
  for (const t of qsTabs) {
    t.setAttribute("aria-selected", String(t === tab));
  }
  const setHtml = (id, val) => { const el = document.getElementById(id); if (el) el.innerHTML = val; };
  const setText = (id, val) => { const el = document.getElementById(id); if (el) el.textContent = val; };
  setHtml("qs-desc-1", cfg.d1);
  setText("qs-cmd-1", cfg.c1);
  setHtml("qs-desc-2", cfg.d2);
  setText("qs-cmd-2", cfg.c2);
  setHtml("qs-desc-3", cfg.d3);
  setText("qs-cmd-3", cfg.c3);
}

bindTabKeyboard(qsTabs, activateQsTab);

// Shared accessible tablist arrow-key handler (selection follows focus)
function bindTabKeyboard(tabs, onSelect) {
  if (!tabs.length) return;
  tabs.forEach((tab, idx) => {
    tab.addEventListener("click", () => onSelect(tab));
    tab.addEventListener("keydown", (e) => {
      let next = null;
      if (e.key === "ArrowRight") next = tabs[(idx + 1) % tabs.length];
      else if (e.key === "ArrowLeft") next = tabs[(idx - 1 + tabs.length) % tabs.length];
      else if (e.key === "Home") next = tabs[0];
      else if (e.key === "End") next = tabs[tabs.length - 1];
      if (next) {
        e.preventDefault();
        next.focus();
        onSelect(next);
      }
    });
  });
}

// Copy buttons for CLI snippets
for (const button of document.querySelectorAll("[data-copy-target]")) {
  button.addEventListener("click", async () => {
    const id = button.getAttribute("data-copy-target");
    const target = id ? document.getElementById(id) : null;
    if (!target) return;
    try {
      await navigator.clipboard.writeText(target.textContent || "");
      const prev = button.textContent;
      button.textContent = "Copied";
      setTimeout(() => {
        button.textContent = prev;
      }, 1500);
    } catch {
      button.textContent = "Copy failed";
    }
  });
}
