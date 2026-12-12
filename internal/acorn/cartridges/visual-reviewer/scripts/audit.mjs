import fs from 'node:fs';
import path from 'node:path';
import { chromium } from 'playwright';

const url = process.argv[2] || process.env.BSQ_PREVIEW_URL || '';
const outDir = process.argv[3] || process.env.BSQ_OUT_DIR || '';

if (!url) {
  console.log(JSON.stringify({ findings: [], artifacts: [] }));
  process.exit(0);
}

const VIEWPORTS = [
  ['desktop-1440x900', 1440, 900],
  ['mobile-390x844', 390, 844],
];

const domAudit = (vpName) => {
  const findings = [];
  const docEl = document.documentElement;
  if (docEl && docEl.scrollWidth > docEl.clientWidth + 1) {
    findings.push({
      severity: 'BLOCKING',
      file: vpName,
      line: 1,
      rule: 'horizontal-overflow',
      viewport: vpName,
      message: `horizontal overflow detected: scrollWidth=${docEl.scrollWidth} > clientWidth=${docEl.clientWidth}`,
    });
  }

  for (const img of document.querySelectorAll('img')) {
    const style = window.getComputedStyle(img);
    if (style.display === 'none' || style.visibility === 'hidden') continue;
    if (!img.complete || img.naturalWidth === 0) {
      findings.push({
        severity: 'BLOCKING',
        file: vpName,
        line: 1,
        rule: 'broken-image',
        viewport: vpName,
        message: `broken image: src=${img.getAttribute('src') || '(none)'}`,
      });
    }
  }

  for (const hdr of document.querySelectorAll('header, nav')) {
    const hs = window.getComputedStyle(hdr);
    if (hs.display === 'none' || hs.visibility === 'hidden') continue;
    const hr = hdr.getBoundingClientRect();
    if (hr.width === 0 || hr.height === 0) {
      findings.push({
        severity: 'BLOCKING',
        file: vpName,
        line: 1,
        rule: 'header-compression',
        viewport: vpName,
        message: `${hdr.tagName.toLowerCase()} has zero rendered dimensions (${hr.width}x${hr.height})`,
      });
    }
  }

  for (const nav of document.querySelectorAll('nav')) {
    const ns = window.getComputedStyle(nav);
    if (ns.display === 'none' || ns.visibility === 'hidden') continue;
    const links = Array.from(nav.querySelectorAll('a, button')).filter((el) => {
      const s = window.getComputedStyle(el);
      if (s.display === 'none' || s.visibility === 'hidden') return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    });
    for (const lnk of links) {
      if (lnk.getClientRects().length > 1) {
        findings.push({
          severity: 'BLOCKING',
          file: vpName,
          line: 1,
          rule: 'nav-item-wrap',
          viewport: vpName,
          message: `nav item wrapped onto multiple lines: "${(lnk.textContent || '').trim().slice(0, 40)}"`,
        });
      }
    }
    for (let i = 0; i < links.length; i++) {
      for (let j = i + 1; j < links.length; j++) {
        const a = links[i].getBoundingClientRect();
        const b = links[j].getBoundingClientRect();
        const xOverlap = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        const yOverlap = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
        if (xOverlap > 2 && yOverlap > 2) {
          findings.push({
            severity: 'BLOCKING',
            file: vpName,
            line: 1,
            rule: 'nav-item-overlap',
            viewport: vpName,
            message: 'overlapping nav controls detected',
          });
        }
      }
    }
  }

  function parseRGBA(str) {
    const m = str && str.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)(?:,\s*([\d.]+))?\)/);
    if (!m) return null;
    return [Number(m[1]), Number(m[2]), Number(m[3]), m[4] !== undefined ? Number(m[4]) : 1];
  }
  function relLum(rgb) {
    const c = rgb.slice(0, 3).map((v) => {
      const s = v / 255;
      return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
  }
  function effectiveBg(el) {
    let cur = el;
    while (cur && cur.nodeType === 1) {
      const cs = window.getComputedStyle(cur);
      if (cs.backgroundImage && cs.backgroundImage !== 'none') {
        return { indeterminate: true };
      }
      const bg = parseRGBA(cs.backgroundColor);
      if (bg && bg[3] >= 0.99) {
        return { rgb: bg };
      }
      cur = cur.parentElement;
    }
    return { rgb: [255, 255, 255, 1] };
  }

  let reportedIndeterminate = false;
  let contrastFailures = 0;
  for (const el of document.querySelectorAll('p, a, button, h1, h2, h3, h4, h5, h6, li, label')) {
    const text = (el.textContent || '').trim();
    if (!text) continue;
    const cs = window.getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden' || Number(cs.opacity) === 0) continue;
    const rect = el.getBoundingClientRect();
    if (rect.width === 0 || rect.height === 0) continue;

    const fg = parseRGBA(cs.color);
    const bgInfo = effectiveBg(el);
    if (bgInfo.indeterminate) {
      if (!reportedIndeterminate) {
        reportedIndeterminate = true;
        findings.push({
          severity: 'ADVISORY',
          file: vpName,
          line: 1,
          rule: 'indeterminate-contrast',
          viewport: vpName,
          message: 'text rendered over gradient or background image; verify contrast manually',
        });
      }
      continue;
    }
    if (fg && bgInfo.rgb) {
      const l1 = relLum(fg);
      const l2 = relLum(bgInfo.rgb);
      const ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
      const fontSize = parseFloat(cs.fontSize) || 16;
      const fontWeight = parseInt(cs.fontWeight, 10) || 400;
      const isLarge = fontSize >= 24 || (fontSize >= 18.66 && fontWeight >= 700);
      const minRatio = isLarge ? 3.0 : 4.5;
      if (ratio < minRatio && contrastFailures < 5) {
        contrastFailures++;
        findings.push({
          severity: 'BLOCKING',
          file: vpName,
          line: 1,
          rule: 'wcag-contrast',
          viewport: vpName,
          message: `contrast ratio ${ratio.toFixed(2)}:1 below ${minRatio}:1 for "${text.slice(0, 32)}"`,
        });
      }
    }
  }

  for (const p of document.querySelectorAll('p')) {
    const text = (p.textContent || '').trim();
    const r = p.getBoundingClientRect();
    if (text.length > 120 && r.width > 900) {
      findings.push({
        severity: 'ADVISORY',
        file: vpName,
        line: 1,
        rule: 'long-line-length',
        viewport: vpName,
        message: `paragraph width ${Math.round(r.width)}px may exceed comfortable reading measure`,
      });
      break;
    }
  }

  return findings;
};

const findings = [];
const artifacts = [];

const browser = await chromium.launch({ headless: true });
try {
  for (const [vpName, width, height] of VIEWPORTS) {
    const context = await browser.newContext({ viewport: { width, height } });
    try {
      const page = await context.newPage();
      if (!page) continue;
      const consoleErrors = [];
      const pageErrors = [];
      const httpErrors = [];

      page.on('console', (msg) => {
        if (msg.type() === 'error') consoleErrors.push(msg.text());
      });
      page.on('pageerror', (err) => pageErrors.push(String(err)));
      page.on('response', (resp) => {
        if (resp.status() >= 400) httpErrors.push(`${resp.status()} ${resp.url()}`);
      });

      await page.goto(url, { waitUntil: 'networkidle', timeout: 20000 });
      if (outDir) {
        fs.mkdirSync(outDir, { recursive: true });
        const shotPath = path.join(outDir, `${vpName}.png`);
        await page.screenshot({ path: shotPath, fullPage: true });
        artifacts.push(shotPath);
      }

      const domFindings = await page.evaluate(domAudit, vpName);
      findings.push(...domFindings);

      for (const msg of consoleErrors.slice(0, 5)) {
        findings.push({ severity: 'BLOCKING', file: vpName, line: 1, rule: 'console-error', viewport: vpName, message: `console error: ${msg}` });
      }
      for (const msg of pageErrors.slice(0, 5)) {
        findings.push({ severity: 'BLOCKING', file: vpName, line: 1, rule: 'page-error', viewport: vpName, message: `uncaught pageerror: ${msg}` });
      }
      for (const msg of httpErrors.slice(0, 5)) {
        findings.push({ severity: 'BLOCKING', file: vpName, line: 1, rule: 'http-error', viewport: vpName, message: `failed HTTP response: ${msg}` });
      }
    } finally {
      await context.close();
    }
  }
} finally {
  await browser.close();
}

console.log(JSON.stringify({ findings, artifacts }));
