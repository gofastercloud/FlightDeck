/* BorderSquirrel Pure-Vanilla CSP-Safe & XSS-Safe Mermaid SVG Renderer */
(function () {
  'use strict';

  const SVG_NS = 'http://www.w3.org/2000/svg';
  let renderSeq = 0;

  function svgEl(tag, attrs, text) {
    const node = document.createElementNS(SVG_NS, tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (v !== undefined && v !== null) {
          node.setAttribute(k, String(v));
        }
      }
    }
    if (text !== undefined && text !== null) {
      node.textContent = String(text);
    }
    return node;
  }

  function domEl(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function stripQuotes(s) {
    const t = String(s || '').trim();
    if ((t.startsWith('"') && t.endsWith('"')) || (t.startsWith("'") && t.endsWith("'"))) {
      return t.slice(1, -1);
    }
    return t;
  }

  function wrapText(text, maxChars) {
    const clean = String(text || '').replace(/\\n/g, '\n').trim();
    if (!clean) return [''];
    const rawLines = clean.split('\n');
    const out = [];
    for (const raw of rawLines) {
      const words = raw.trim().split(/\s+/);
      let line = '';
      for (const w of words) {
        if (!line) {
          line = w;
        } else if (line.length + 1 + w.length <= maxChars) {
          line += ' ' + w;
        } else {
          out.push(line);
          line = w;
        }
      }
      if (line) out.push(line);
    }
    return out.length > 0 ? out : [''];
  }

  function renderWrappedText(parent, lines, cx, cy, lineHeight, className) {
    const textNode = svgEl('text', {
      x: cx,
      y: cy,
      class: className || 'mmd-label',
      'text-anchor': 'middle',
      'dominant-baseline': 'central',
    });
    const totalH = (lines.length - 1) * lineHeight;
    const startDy = -totalH / 2;
    lines.forEach((ln, idx) => {
      const tspan = svgEl('tspan', {
        x: cx,
        y: cy + startDy + idx * lineHeight,
      }, ln);
      textNode.appendChild(tspan);
    });
    parent.appendChild(textNode);
    return textNode;
  }

  /* ------------------------------------------------------------------ *
   * Flowchart / Graph Parser
   * ------------------------------------------------------------------ */

  function parseNodeToken(raw) {
    const s = String(raw || '').trim();
    if (!s) return null;

    // Match id + optional shape delimiters
    const patterns = [
      { re: /^([A-Za-z0-9_.-]+)\s*\[\(([\s\S]*?)\)\]$/, shape: 'cylinder' },
      { re: /^([A-Za-z0-9_.-]+)\s*\(\[([\s\S]*?)\]\)$/, shape: 'stadium' },
      { re: /^([A-Za-z0-9_.-]+)\s*\{\{([\s\S]*?)\}\}$/, shape: 'hexagon' },
      { re: /^([A-Za-z0-9_.-]+)\s*\(\(([\s\S]*?)\)\)$/, shape: 'circle' },
      { re: /^([A-Za-z0-9_.-]+)\s*\{([\s\S]*?)\}$/, shape: 'diamond' },
      { re: /^([A-Za-z0-9_.-]+)\s*\(([\s\S]*?)\)$/, shape: 'rounded' },
      { re: /^([A-Za-z0-9_.-]+)\s*\[([\s\S]*?)\]$/, shape: 'rect' },
      { re: /^([A-Za-z0-9_.-]+)$/, shape: 'bare' },
    ];
    for (const p of patterns) {
      const m = p.re.exec(s);
      if (m) {
        return {
          id: m[1],
          shape: p.shape === 'bare' ? null : p.shape,
          label: p.shape === 'bare' ? null : stripQuotes(m[2]),
        };
      }
    }
    return null;
  }

  // Split an edge line into segments: nodeSpec, edgeOp, edgeLabel, nodeSpec...
  function parseEdgeLine(line) {
    // Supported arrow operators with optional |label|
    const opRe = /(-+\.-+>|-\.-|==+>|===|--+>>|--+>|--+[xo]|---+)(?:\s*\|([^|]*)\|)?/g;
    const parts = [];
    let lastIdx = 0;
    let match;
    while ((match = opRe.exec(line)) !== null) {
      const left = line.slice(lastIdx, match.index).trim();
      const op = match[1];
      const pipeLabel = match[2] !== undefined ? stripQuotes(match[2]) : '';
      parts.push({ left, op, label: pipeLabel });
      lastIdx = opRe.lastIndex;
    }
    if (parts.length === 0) return null;
    const tail = line.slice(lastIdx).trim();
    if (!tail) return null;

    const edges = [];
    for (let i = 0; i < parts.length; i += 1) {
      const fromSpec = parts[i].left;
      const toSpec = i + 1 < parts.length ? parts[i + 1].left : tail;
      if (!fromSpec || !toSpec) continue;

      let style = 'solid';
      if (parts[i].op.includes('.')) style = 'dashed';
      else if (parts[i].op.includes('=')) style = 'thick';

      const fromList = fromSpec.split('&').map((x) => x.trim()).filter(Boolean);
      const toList = toSpec.split('&').map((x) => x.trim()).filter(Boolean);
      for (const f of fromList) {
        for (const t of toList) {
          edges.push({ fromRaw: f, toRaw: t, label: parts[i].label, style });
        }
      }
    }
    return edges;
  }

  function parseFlowchart(source) {
    const lines = String(source || '').replace(/\r\n/g, '\n').split('\n');
    let dir = 'TD';
    let headerFound = false;

    const nodes = new Map();
    const edges = [];
    const subgraphs = [];
    const sgStack = [];

    function ensureNode(parsed) {
      if (!parsed || !parsed.id) return null;
      let existing = nodes.get(parsed.id);
      if (!existing) {
        existing = {
          id: parsed.id,
          label: parsed.label !== null ? parsed.label : parsed.id,
          shape: parsed.shape || 'rect',
          subgraph: sgStack.length > 0 ? sgStack[sgStack.length - 1].id : null,
        };
        nodes.set(parsed.id, existing);
      } else {
        if (parsed.label !== null) existing.label = parsed.label;
        if (parsed.shape) existing.shape = parsed.shape;
        if (!existing.subgraph && sgStack.length > 0) {
          existing.subgraph = sgStack[sgStack.length - 1].id;
        }
      }
      if (sgStack.length > 0) {
        const sg = sgStack[sgStack.length - 1];
        if (!sg.nodeIds.includes(existing.id)) {
          sg.nodeIds.push(existing.id);
        }
      }
      return existing;
    }

    for (const rawLine of lines) {
      const line = rawLine.trim();
      if (!line || line.startsWith('%%')) continue;

      if (!headerFound) {
        const hdr = /^(?:flowchart|graph)\s+(TD|TB|LR|RL|BT)\b/i.exec(line);
        if (hdr) {
          dir = hdr[1].toUpperCase();
          if (dir === 'TB') dir = 'TD';
          headerFound = true;
          continue;
        }
        // Check if bare "flowchart" or "graph"
        if (/^(?:flowchart|graph)$/i.test(line)) {
          headerFound = true;
          continue;
        }
        return null;
      }

      if (/^(?:classDef|class|style|linkStyle|click|direction)\b/i.test(line)) {
        continue;
      }

      if (/^subgraph\b/i.test(line)) {
        const rest = line.slice('subgraph'.length).trim();
        let id = rest;
        let label = rest;
        const bracketMatch = /^([A-Za-z0-9_.-]+)\s*\[([\s\S]*)\]$/.exec(rest);
        if (bracketMatch) {
          id = bracketMatch[1];
          label = stripQuotes(bracketMatch[2]);
        } else {
          label = stripQuotes(rest);
          id = label.replace(/[^A-Za-z0-9_.-]+/g, '_') || `sg_${subgraphs.length + 1}`;
        }
        const sg = {
          id,
          label,
          parent: sgStack.length > 0 ? sgStack[sgStack.length - 1].id : null,
          nodeIds: [],
        };
        subgraphs.push(sg);
        sgStack.push(sg);
        continue;
      }

      if (line === 'end') {
        if (sgStack.length > 0) sgStack.pop();
        continue;
      }

      // Strip trailing semicolon if any
      const cleanLine = line.replace(/;\s*$/, '').trim();
      const parsedEdges = parseEdgeLine(cleanLine);
      if (parsedEdges && parsedEdges.length > 0) {
        for (const pe of parsedEdges) {
          const fn = ensureNode(parseNodeToken(pe.fromRaw));
          const tn = ensureNode(parseNodeToken(pe.toRaw));
          if (fn && tn) {
            edges.push({ from: fn.id, to: tn.id, label: pe.label, style: pe.style });
          }
        }
        continue;
      }

      const singleNode = parseNodeToken(cleanLine);
      if (singleNode) {
        ensureNode(singleNode);
      }
    }

    if (!headerFound || nodes.size === 0) return null;
    return { type: 'flowchart', dir, nodes, edges, subgraphs };
  }

  /* ------------------------------------------------------------------ *
   * Flowchart Layered Layout & SVG Renderer
   * ------------------------------------------------------------------ */

  function layoutAndRenderFlowchart(ast) {
    const isHoriz = ast.dir === 'LR' || ast.dir === 'RL';
    const reverseDir = ast.dir === 'RL' || ast.dir === 'BT';

    const nodeList = Array.from(ast.nodes.values());
    const adj = new Map();
    const inDeg = new Map();
    for (const n of nodeList) {
      adj.set(n.id, []);
      inDeg.set(n.id, 0);
    }
    for (const e of ast.edges) {
      if (e.from !== e.to && adj.has(e.from) && adj.has(e.to)) {
        adj.get(e.from).push(e.to);
        inDeg.set(e.to, inDeg.get(e.to) + 1);
      }
    }

    // Break cycles via DFS back-edge detection for clean topological layering
    const state = new Map(); // 0=unvisited, 1=visiting, 2=done
    const dagEdges = new Set();
    function dfs(u) {
      state.set(u, 1);
      for (const v of adj.get(u) || []) {
        const st = state.get(v) || 0;
        if (st === 0) {
          dagEdges.add(`${u}->${v}`);
          dfs(v);
        } else if (st === 2) {
          dagEdges.add(`${u}->${v}`);
        }
      }
      state.set(u, 2);
    }
    for (const n of nodeList) {
      if ((inDeg.get(n.id) || 0) === 0 && !state.get(n.id)) dfs(n.id);
    }
    for (const n of nodeList) {
      if (!state.get(n.id)) dfs(n.id);
    }

    // Longest-path layering on DAG edges
    const layer = new Map();
    for (const n of nodeList) layer.set(n.id, 0);
    for (let iter = 0; iter < nodeList.length; iter += 1) {
      let changed = false;
      for (const key of dagEdges) {
        const [u, v] = key.split('->');
        const nextL = (layer.get(u) || 0) + 1;
        if (nextL > (layer.get(v) || 0)) {
          layer.set(v, nextL);
          changed = true;
        }
      }
      if (!changed) break;
    }

    const maxLayer = Math.max(0, ...Array.from(layer.values()));
    if (reverseDir) {
      for (const n of nodeList) {
        layer.set(n.id, maxLayer - (layer.get(n.id) || 0));
      }
    }

    // Measure node boxes
    const charW = 7.4;
    const lineH = 17;
    const padX = 24;
    const padY = 16;
    const maxChars = isHoriz ? 26 : 28;
    for (const n of nodeList) {
      n.lines = wrapText(n.label, maxChars);
      const longest = Math.max(...n.lines.map((l) => l.length), 4);
      let w = Math.max(110, Math.min(240, longest * charW + padX * 2));
      let h = Math.max(46, n.lines.length * lineH + padY * 2);
      if (n.shape === 'diamond') {
        w += 34;
        h += 22;
      } else if (n.shape === 'circle') {
        const d = Math.max(w, h, 72);
        w = d;
        h = d;
      } else if (n.shape === 'cylinder') {
        h += 14;
      } else if (n.shape === 'hexagon') {
        w += 22;
      }
      n.w = Math.round(w);
      n.h = Math.round(h);
    }

    // Group into layers & sort by subgraph + insertion order to keep trust boundaries tidy
    const layers = Array.from({ length: maxLayer + 1 }, () => []);
    for (const n of nodeList) {
      layers[layer.get(n.id) || 0].push(n);
    }
    for (const grp of layers) {
      grp.sort((a, b) => {
        const sa = a.subgraph || '';
        const sb = b.subgraph || '';
        if (sa !== sb) return sa.localeCompare(sb);
        return 0;
      });
    }

    const hasEdgeLabels = ast.edges.some((e) => e.label && e.label.trim().length > 0);
    const layerGap = isHoriz ? (hasEdgeLabels ? 118 : 74) : (hasEdgeLabels ? 86 : 62);
    const nodeGap = isHoriz ? 34 : 38;
    const margin = 44;

    // Position nodes
    const layerSizes = layers.map((grp) => {
      if (grp.length === 0) return 0;
      return isHoriz
        ? Math.max(...grp.map((n) => n.w))
        : Math.max(...grp.map((n) => n.h));
    });

    const layerPos = [];
    let cursor = margin;
    for (let i = 0; i < layers.length; i += 1) {
      layerPos.push(cursor);
      cursor += layerSizes[i] + layerGap;
    }

    const totalCross = layers.map((grp) => {
      if (grp.length === 0) return 0;
      const sum = grp.reduce((acc, n) => acc + (isHoriz ? n.h : n.w), 0);
      return sum + (grp.length - 1) * nodeGap;
    });
    const maxCross = Math.max(200, ...totalCross);

    for (let i = 0; i < layers.length; i += 1) {
      const grp = layers[i];
      let crossCursor = margin + (maxCross - totalCross[i]) / 2;
      for (const n of grp) {
        if (isHoriz) {
          n.x = layerPos[i] + (layerSizes[i] - n.w) / 2;
          n.y = crossCursor;
          crossCursor += n.h + nodeGap;
        } else {
          n.x = crossCursor;
          n.y = layerPos[i] + (layerSizes[i] - n.h) / 2;
          crossCursor += n.w + nodeGap;
        }
        n.cx = n.x + n.w / 2;
        n.cy = n.y + n.h / 2;
      }
    }

    // Compute subgraph bounds (reverse order so nested subgraphs expand parents)
    const sgBounds = new Map();
    const sgPadX = 20;
    const sgPadTop = 34;
    const sgPadBottom = 18;
    for (let i = ast.subgraphs.length - 1; i >= 0; i -= 1) {
      const sg = ast.subgraphs[i];
      let minX = Infinity;
      let minY = Infinity;
      let maxX = -Infinity;
      let maxY = -Infinity;
      for (const nid of sg.nodeIds) {
        const n = ast.nodes.get(nid);
        if (!n) continue;
        minX = Math.min(minX, n.x);
        minY = Math.min(minY, n.y);
        maxX = Math.max(maxX, n.x + n.w);
        maxY = Math.max(maxY, n.y + n.h);
      }
      for (const child of ast.subgraphs) {
        if (child.parent === sg.id && sgBounds.has(child.id)) {
          const cb = sgBounds.get(child.id);
          minX = Math.min(minX, cb.x);
          minY = Math.min(minY, cb.y);
          maxX = Math.max(maxX, cb.x + cb.w);
          maxY = Math.max(maxY, cb.y + cb.h);
        }
      }
      if (minX !== Infinity) {
        sgBounds.set(sg.id, {
          x: minX - sgPadX,
          y: minY - sgPadTop,
          w: (maxX - minX) + sgPadX * 2,
          h: (maxY - minY) + sgPadTop + sgPadBottom,
        });
      }
    }

    // Compute overall viewBox bounds
    let vbMinX = margin;
    let vbMinY = margin;
    let vbMaxX = 0;
    let vbMaxY = 0;
    for (const n of nodeList) {
      vbMinX = Math.min(vbMinX, n.x);
      vbMinY = Math.min(vbMinY, n.y);
      vbMaxX = Math.max(vbMaxX, n.x + n.w);
      vbMaxY = Math.max(vbMaxY, n.y + n.h);
    }
    for (const b of sgBounds.values()) {
      vbMinX = Math.min(vbMinX, b.x);
      vbMinY = Math.min(vbMinY, b.y);
      vbMaxX = Math.max(vbMaxX, b.x + b.w);
      vbMaxY = Math.max(vbMaxY, b.y + b.h);
    }

    const pad = 28;
    const svgW = Math.max(320, Math.ceil(vbMaxX - vbMinX + pad * 2));
    const svgH = Math.max(180, Math.ceil(vbMaxY - vbMinY + pad * 2));

    const svg = svgEl('svg', {
      class: 'mmd-svg',
      viewBox: `${Math.floor(vbMinX - pad)} ${Math.floor(vbMinY - pad)} ${svgW} ${svgH}`,
      role: 'img',
      'aria-label': `Mermaid flowchart (${ast.dir})`,
    });

    // Arrowhead markers
    const arrowId = `mmd-arrow-${++renderSeq}`;
    const defs = svgEl('defs');
    const marker = svgEl('marker', {
      id: arrowId,
      viewBox: '0 0 10 10',
      refX: '9',
      refY: '5',
      markerWidth: '7',
      markerHeight: '7',
      orient: 'auto-start-reverse',
    });
    marker.appendChild(svgEl('path', { d: 'M 0 1.5 L 10 5 L 0 8.5 z', class: 'mmd-arrow-head' }));
    defs.appendChild(marker);
    svg.appendChild(defs);

    // 1. Subgraphs
    const sgGroup = svgEl('g', { class: 'mmd-subgraphs' });
    for (const sg of ast.subgraphs) {
      const b = sgBounds.get(sg.id);
      if (!b) continue;
      const g = svgEl('g', { class: 'mmd-subgraph' });
      g.appendChild(svgEl('rect', {
        x: b.x,
        y: b.y,
        width: b.w,
        height: b.h,
        rx: 10,
        ry: 10,
        class: 'mmd-subgraph-box',
      }));
      g.appendChild(svgEl('text', {
        x: b.x + 12,
        y: b.y + 20,
        class: 'mmd-subgraph-title',
      }, sg.label));
      sgGroup.appendChild(g);
    }
    svg.appendChild(sgGroup);

    // 2. Edges
    const edgeGroup = svgEl('g', { class: 'mmd-edges' });
    const labelPlacements = [];
    ast.edges.forEach((e, idx) => {
      const fn = ast.nodes.get(e.from);
      const tn = ast.nodes.get(e.to);
      if (!fn || !tn) return;

      let x1 = fn.cx;
      let y1 = fn.cy;
      let x2 = tn.cx;
      let y2 = tn.cy;

      if (e.from === e.to) {
        // Self-loop
        const rx = fn.x + fn.w;
        const pathD = `M ${rx} ${fn.cy - 10} C ${rx + 42} ${fn.cy - 34}, ${rx + 42} ${fn.cy + 34}, ${rx} ${fn.cy + 10}`;
        edgeGroup.appendChild(svgEl('path', {
          d: pathD,
          class: `mmd-edge-path mmd-edge-${e.style}`,
          'marker-end': `url(#${arrowId})`,
        }));
        return;
      }

      if (isHoriz) {
        if (fn.cx <= tn.cx) {
          x1 = fn.x + fn.w;
          x2 = tn.x;
        } else {
          x1 = fn.x;
          x2 = tn.x + tn.w;
        }
      } else {
        if (fn.cy <= tn.cy) {
          y1 = fn.y + fn.h;
          y2 = tn.y;
        } else {
          y1 = fn.y;
          y2 = tn.y + tn.h;
        }
      }

      const dx = x2 - x1;
      const dy = y2 - y1;
      let pathD;
      let mx = (x1 + x2) / 2;
      let my = (y1 + y2) / 2;

      const isBackward = isHoriz ? (fn.cx > tn.cx) : (fn.cy > tn.cy);
      if (isBackward) {
        const arc = (idx % 2 === 0 ? -1 : 1) * 44;
        if (isHoriz) {
          pathD = `M ${x1} ${y1} C ${x1} ${y1 + arc * 1.4}, ${x2} ${y2 + arc * 1.4}, ${x2} ${y2}`;
          my += arc * 1.05;
        } else {
          pathD = `M ${x1} ${y1} C ${x1 + arc * 1.4} ${y1}, ${x2 + arc * 1.4} ${y2}, ${x2} ${y2}`;
          mx += arc * 1.05;
        }
      } else if (isHoriz) {
        const c1x = x1 + dx * 0.48;
        const c2x = x2 - dx * 0.48;
        pathD = `M ${x1} ${y1} C ${c1x} ${y1}, ${c2x} ${y2}, ${x2} ${y2}`;
      } else {
        const c1y = y1 + dy * 0.48;
        const c2y = y2 - dy * 0.48;
        pathD = `M ${x1} ${y1} C ${x1} ${c1y}, ${x2} ${c2y}, ${x2} ${y2}`;
      }

      edgeGroup.appendChild(svgEl('path', {
        d: pathD,
        class: `mmd-edge-path mmd-edge-${e.style}`,
        'marker-end': `url(#${arrowId})`,
      }));

      if (e.label) {
        const lblLines = wrapText(e.label, 22);
        const lw = Math.min(180, Math.max(...lblLines.map((l) => l.length), 3) * 6.4 + 14);
        const lh = lblLines.length * 14 + 8;
        // Nudge if colliding with previous label
        for (const prev of labelPlacements) {
          if (Math.abs(mx - prev.x) < (lw + prev.w) / 2 && Math.abs(my - prev.y) < (lh + prev.h) / 2) {
            my += lh + 4;
          }
        }
        labelPlacements.push({ x: mx, y: my, w: lw, h: lh });
        const lg = svgEl('g', { class: 'mmd-edge-label-group' });
        lg.appendChild(svgEl('rect', {
          x: mx - lw / 2,
          y: my - lh / 2,
          width: lw,
          height: lh,
          rx: 6,
          ry: 6,
          class: 'mmd-edge-label-bg',
        }));
        renderWrappedText(lg, lblLines, mx, my, 14, 'mmd-edge-label');
        edgeGroup.appendChild(lg);
      }
    });
    svg.appendChild(edgeGroup);

    // 3. Nodes
    const nodeGroup = svgEl('g', { class: 'mmd-nodes' });
    for (const n of nodeList) {
      const g = svgEl('g', { class: 'mmd-node' });
      const { x, y, w, h, cx, cy } = n;

      if (n.shape === 'diamond') {
        const pts = `${cx},${y} ${x + w},${cy} ${cx},${y + h} ${x},${cy}`;
        g.appendChild(svgEl('polygon', { points: pts, class: 'mmd-node-shape' }));
      } else if (n.shape === 'hexagon') {
        const inset = 14;
        const pts = `${x + inset},${y} ${x + w - inset},${y} ${x + w},${cy} ${x + w - inset},${y + h} ${x + inset},${y + h} ${x},${cy}`;
        g.appendChild(svgEl('polygon', { points: pts, class: 'mmd-node-shape' }));
      } else if (n.shape === 'circle') {
        g.appendChild(svgEl('circle', { cx, cy, r: w / 2, class: 'mmd-node-shape' }));
      } else if (n.shape === 'cylinder') {
        const ry = 8;
        const bodyD = `M ${x} ${y + ry} L ${x} ${y + h - ry} A ${w / 2} ${ry} 0 0 0 ${x + w} ${y + h - ry} L ${x + w} ${y + ry} Z`;
        g.appendChild(svgEl('path', { d: bodyD, class: 'mmd-node-shape' }));
        g.appendChild(svgEl('ellipse', { cx, cy: y + ry, rx: w / 2, ry, class: 'mmd-node-shape' }));
      } else {
        const radius = n.shape === 'stadium' ? Math.round(h / 2) : (n.shape === 'rounded' ? 12 : 6);
        g.appendChild(svgEl('rect', {
          x,
          y,
          width: w,
          height: h,
          rx: radius,
          ry: radius,
          class: 'mmd-node-shape',
        }));
      }

      renderWrappedText(g, n.lines, cx, n.shape === 'cylinder' ? cy + 4 : cy, lineH, 'mmd-label');
      nodeGroup.appendChild(g);
    }
    svg.appendChild(nodeGroup);

    return svg;
  }

  /* ------------------------------------------------------------------ *
   * Sequence Diagram Parser & Renderer
   * ------------------------------------------------------------------ */

  function parseSequence(source) {
    const lines = String(source || '').replace(/\r\n/g, '\n').split('\n');
    let headerFound = false;
    const participants = [];
    const partMap = new Map();
    const events = [];

    function ensureParticipant(id, label, kind) {
      const cleanId = String(id || '').trim();
      if (!cleanId) return null;
      let p = partMap.get(cleanId);
      if (!p) {
        p = { id: cleanId, label: label || cleanId, kind: kind || 'participant' };
        partMap.set(cleanId, p);
        participants.push(p);
      } else if (label) {
        p.label = label;
      }
      return p;
    }

    for (const rawLine of lines) {
      const line = rawLine.trim();
      if (!line || line.startsWith('%%')) continue;

      if (!headerFound) {
        if (/^sequenceDiagram\b/i.test(line)) {
          headerFound = true;
          continue;
        }
        return null;
      }

      const partMatch = /^(participant|actor)\s+([A-Za-z0-9_.-]+)(?:\s+as\s+(.+))?$/i.exec(line);
      if (partMatch) {
        ensureParticipant(partMatch[2], stripQuotes(partMatch[3] || partMatch[2]), partMatch[1].toLowerCase());
        continue;
      }

      const blockStart = /^(alt|opt|loop|par|critical)\s*(.*)$/i.exec(line);
      if (blockStart) {
        events.push({ type: 'block_start', kind: blockStart[1].toLowerCase(), label: stripQuotes(blockStart[2]) });
        continue;
      }
      const blockElse = /^(else|and)\s*(.*)$/i.exec(line);
      if (blockElse) {
        events.push({ type: 'block_else', kind: blockElse[1].toLowerCase(), label: stripQuotes(blockElse[2]) });
        continue;
      }
      if (line === 'end') {
        events.push({ type: 'block_end' });
        continue;
      }

      const noteMatch = /^note\s+(over|left of|right of)\s+([^:]+):\s*(.+)$/i.exec(line);
      if (noteMatch) {
        const targets = noteMatch[2].split(',').map((t) => t.trim()).filter(Boolean);
        for (const t of targets) ensureParticipant(t);
        events.push({
          type: 'note',
          pos: noteMatch[1].toLowerCase(),
          targets,
          text: stripQuotes(noteMatch[3]),
        });
        continue;
      }

      const msgMatch = /^([A-Za-z0-9_.-]+?)\s*(-->>|->>|-->|->|--x|-x)[+-]?\s*([A-Za-z0-9_.-]+)\s*:\s*(.*)$/.exec(line);
      if (msgMatch) {
        const from = ensureParticipant(msgMatch[1]);
        const to = ensureParticipant(msgMatch[3]);
        const arrow = msgMatch[2];
        events.push({
          type: 'msg',
          from: from.id,
          to: to.id,
          dashed: arrow.startsWith('--'),
          label: stripQuotes(msgMatch[4]),
        });
      }
    }

    if (!headerFound || participants.length === 0) return null;
    return { type: 'sequence', participants, events };
  }

  function layoutAndRenderSequence(ast) {
    const colGap = 156;
    const boxW = 132;
    const boxH = 44;
    const padX = 28;
    const topY = 24;

    const pIndex = new Map();
    ast.participants.forEach((p, idx) => {
      p.cx = padX + boxW / 2 + idx * colGap;
      pIndex.set(p.id, idx);
    });

    const totalW = Math.max(320, padX * 2 + (ast.participants.length - 1) * colGap + boxW);

    // Measure rows
    let y = topY + boxH + 28;
    const rowItems = [];
    const blockStack = [];
    const blocks = [];

    for (const ev of ast.events) {
      if (ev.type === 'block_start') {
        const blk = { kind: ev.kind, label: ev.label, y1: y, y2: y + 40, dividers: [] };
        blockStack.push(blk);
        blocks.push(blk);
        y += 28;
      } else if (ev.type === 'block_else') {
        if (blockStack.length > 0) {
          blockStack[blockStack.length - 1].dividers.push({ y, label: ev.label });
        }
        y += 24;
      } else if (ev.type === 'block_end') {
        if (blockStack.length > 0) {
          const blk = blockStack.pop();
          blk.y2 = y + 10;
        }
        y += 18;
      } else if (ev.type === 'note') {
        const lines = wrapText(ev.text, 24);
        const h = lines.length * 15 + 14;
        rowItems.push({ ...ev, y, h, lines });
        y += h + 16;
      } else if (ev.type === 'msg') {
        const lines = wrapText(ev.label, 28);
        const stepH = ev.from === ev.to ? Math.max(46, lines.length * 15 + 26) : Math.max(42, lines.length * 15 + 20);
        rowItems.push({ ...ev, y, lines });
        y += stepH;
      }
    }

    const bottomY = y + 14;
    const totalH = bottomY + boxH + 24;

    const svg = svgEl('svg', {
      class: 'mmd-svg mmd-seq-svg',
      viewBox: `0 0 ${totalW} ${totalH}`,
      role: 'img',
      'aria-label': 'Mermaid sequence diagram',
    });

    const seqArrowId = `mmd-seq-arrow-${++renderSeq}`;
    const defs = svgEl('defs');
    const marker = svgEl('marker', {
      id: seqArrowId,
      viewBox: '0 0 10 10',
      refX: '9',
      refY: '5',
      markerWidth: '7',
      markerHeight: '7',
      orient: 'auto-start-reverse',
    });
    marker.appendChild(svgEl('path', { d: 'M 0 1.5 L 10 5 L 0 8.5 z', class: 'mmd-arrow-head' }));
    defs.appendChild(marker);
    svg.appendChild(defs);

    // 1. Lifelines
    const lifeGroup = svgEl('g', { class: 'mmd-seq-lifelines' });
    for (const p of ast.participants) {
      lifeGroup.appendChild(svgEl('line', {
        x1: p.cx,
        y1: topY + boxH,
        x2: p.cx,
        y2: bottomY,
        class: 'mmd-seq-lifeline',
      }));
    }
    svg.appendChild(lifeGroup);

    // 2. Blocks (alt/opt/loop)
    const blkGroup = svgEl('g', { class: 'mmd-seq-blocks' });
    for (const blk of blocks) {
      blkGroup.appendChild(svgEl('rect', {
        x: 12,
        y: blk.y1,
        width: totalW - 24,
        height: Math.max(40, blk.y2 - blk.y1),
        rx: 6,
        ry: 6,
        class: 'mmd-subgraph-box',
      }));
      blkGroup.appendChild(svgEl('text', {
        x: 22,
        y: blk.y1 + 17,
        class: 'mmd-subgraph-title',
      }, blk.label ? `${blk.kind} [${blk.label}]` : blk.kind));
      for (const div of blk.dividers) {
        blkGroup.appendChild(svgEl('line', {
          x1: 12,
          y1: div.y,
          x2: totalW - 12,
          y2: div.y,
          class: 'mmd-seq-lifeline',
        }));
        if (div.label) {
          blkGroup.appendChild(svgEl('text', {
            x: 22,
            y: div.y + 15,
            class: 'mmd-edge-label',
          }, `[${div.label}]`));
        }
      }
    }
    svg.appendChild(blkGroup);

    // 3. Messages & Notes
    const msgGroup = svgEl('g', { class: 'mmd-seq-messages' });
    for (const item of rowItems) {
      if (item.type === 'note') {
        const firstP = ast.participants[pIndex.get(item.targets[0]) || 0];
        const lastP = ast.participants[pIndex.get(item.targets[item.targets.length - 1]) || 0];
        let nx = (firstP.cx + lastP.cx) / 2;
        if (item.pos === 'left of') nx = firstP.cx - 84;
        if (item.pos === 'right of') nx = firstP.cx + 84;
        const nw = 150;
        msgGroup.appendChild(svgEl('rect', {
          x: nx - nw / 2,
          y: item.y,
          width: nw,
          height: item.h,
          rx: 5,
          ry: 5,
          class: 'mmd-edge-label-bg',
        }));
        renderWrappedText(msgGroup, item.lines, nx, item.y + item.h / 2, 15, 'mmd-edge-label');
        continue;
      }

      const fp = ast.participants[pIndex.get(item.from)];
      const tp = ast.participants[pIndex.get(item.to)];
      if (!fp || !tp) continue;

      const lineY = item.y + item.lines.length * 15 + 6;
      if (fp.id === tp.id) {
        const loopD = `M ${fp.cx} ${lineY - 12} L ${fp.cx + 44} ${lineY - 12} L ${fp.cx + 44} ${lineY + 12} L ${fp.cx + 2} ${lineY + 12}`;
        msgGroup.appendChild(svgEl('path', {
          d: loopD,
          class: `mmd-edge-path ${item.dashed ? 'mmd-edge-dashed' : 'mmd-edge-solid'}`,
          'marker-end': `url(#${seqArrowId})`,
        }));
        renderWrappedText(msgGroup, item.lines, fp.cx + 22, item.y + 8, 15, 'mmd-edge-label');
      } else {
        const x1 = fp.cx;
        const x2 = tp.cx + (fp.cx < tp.cx ? -2 : 2);
        msgGroup.appendChild(svgEl('line', {
          x1,
          y1: lineY,
          x2,
          y2: lineY,
          class: `mmd-edge-path ${item.dashed ? 'mmd-edge-dashed' : 'mmd-edge-solid'}`,
          'marker-end': `url(#${seqArrowId})`,
        }));
        renderWrappedText(msgGroup, item.lines, (x1 + x2) / 2, item.y + 8, 15, 'mmd-edge-label');
      }
    }
    svg.appendChild(msgGroup);

    // 4. Participant headers (top & bottom)
    const partGroup = svgEl('g', { class: 'mmd-seq-participants' });
    for (const p of ast.participants) {
      const pLines = wrapText(p.label, 18);
      for (const py of [topY, bottomY]) {
        const g = svgEl('g', { class: 'mmd-node' });
        g.appendChild(svgEl('rect', {
          x: p.cx - boxW / 2,
          y: py,
          width: boxW,
          height: boxH,
          rx: 8,
          ry: 8,
          class: 'mmd-node-shape',
        }));
        renderWrappedText(g, pLines, p.cx, py + boxH / 2, 15, 'mmd-label');
        partGroup.appendChild(g);
      }
    }
    svg.appendChild(partGroup);

    return svg;
  }

  /* ------------------------------------------------------------------ *
   * Public Render Entry Point
   * ------------------------------------------------------------------ */

  function renderDiagram(container, source) {
    const raw = String(source || '').trim();
    const wrap = domEl('div', 'mmd-card');

    let ast = null;
    let svg = null;
    let kindLabel = 'Mermaid';

    try {
      ast = parseFlowchart(raw);
      if (ast) {
        kindLabel = `Flowchart (${ast.dir})`;
        svg = layoutAndRenderFlowchart(ast);
      } else {
        ast = parseSequence(raw);
        if (ast) {
          kindLabel = 'Sequence Diagram';
          svg = layoutAndRenderSequence(ast);
        }
      }
    } catch (_err) {
      svg = null;
    }

    if (!svg) {
      const hdr = domEl('div', 'mmd-toolbar');
      hdr.appendChild(domEl('span', 'mmd-kind-pill', 'Mermaid source (preview unavailable)'));
      wrap.appendChild(hdr);
      const pre = domEl('pre', 'mmd-raw-pre');
      pre.appendChild(domEl('code', null, raw));
      wrap.appendChild(pre);
      container.appendChild(wrap);
      return;
    }

    let zoom = 1;
    let showSource = false;

    const toolbar = domEl('div', 'mmd-toolbar');
    toolbar.appendChild(domEl('span', 'mmd-kind-pill', kindLabel));

    const controls = domEl('div', 'mmd-controls');
    const zoomOutBtn = domEl('button', 'btn btn-ghost btn-sm mmd-btn', '−');
    zoomOutBtn.type = 'button';
    zoomOutBtn.setAttribute('aria-label', 'Zoom out diagram');
    const zoomResetBtn = domEl('button', 'btn btn-ghost btn-sm mmd-btn', '100%');
    zoomResetBtn.type = 'button';
    zoomResetBtn.setAttribute('aria-label', 'Reset diagram zoom');
    const zoomInBtn = domEl('button', 'btn btn-ghost btn-sm mmd-btn', '+');
    zoomInBtn.type = 'button';
    zoomInBtn.setAttribute('aria-label', 'Zoom in diagram');
    const srcBtn = domEl('button', 'btn btn-ghost btn-sm mmd-btn', 'Source');
    srcBtn.type = 'button';
    srcBtn.setAttribute('aria-pressed', 'false');

    controls.appendChild(zoomOutBtn);
    controls.appendChild(zoomResetBtn);
    controls.appendChild(zoomInBtn);
    controls.appendChild(srcBtn);
    toolbar.appendChild(controls);
    wrap.appendChild(toolbar);

    const viewport = domEl('div', 'mmd-viewport');
    const stage = domEl('div', 'mmd-stage');
    stage.appendChild(svg);
    viewport.appendChild(stage);
    wrap.appendChild(viewport);

    const rawPre = domEl('pre', 'mmd-raw-pre');
    rawPre.hidden = true;
    rawPre.appendChild(domEl('code', null, raw));
    wrap.appendChild(rawPre);

    function applyZoom() {
      zoomResetBtn.textContent = `${Math.round(zoom * 100)}%`;
      if (zoom === 1) {
        stage.style.removeProperty('width');
      } else {
        stage.style.width = `${Math.round(zoom * 100)}%`;
      }
    }

    zoomOutBtn.addEventListener('click', () => {
      zoom = Math.max(0.5, Number((zoom - 0.25).toFixed(2)));
      applyZoom();
    });
    zoomInBtn.addEventListener('click', () => {
      zoom = Math.min(2.5, Number((zoom + 0.25).toFixed(2)));
      applyZoom();
    });
    zoomResetBtn.addEventListener('click', () => {
      zoom = 1;
      applyZoom();
    });
    srcBtn.addEventListener('click', () => {
      showSource = !showSource;
      viewport.hidden = showSource;
      rawPre.hidden = !showSource;
      srcBtn.classList.toggle('is-active', showSource);
      srcBtn.setAttribute('aria-pressed', String(showSource));
    });

    container.appendChild(wrap);
  }

  window.BSQMermaid = {
    render: renderDiagram,
    parseFlowchart,
    parseSequence,
  };
}());
