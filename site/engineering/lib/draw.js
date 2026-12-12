const rough = require('roughjs/bundled/rough.cjs.js');

const gen = rough.generator();

const C = {
  ink: '#141413', ink2: '#3d3d3a', gray: '#87867f', line: '#b0aea5', faint: '#e8e6dc',
  card: '#f0eee6', paper: '#faf9f5', white: '#ffffff',
  acc: '#d97757', accSoft: '#f6dccf', accFaint: '#fbeee7',
  sky: '#5f8fbf', skySoft: '#dce7f1',
  olive: '#788c5d', oliveSoft: '#e3e9d8',
};

const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
const r1 = (d) => d.replace(/-?\d+\.\d+/g, (m) => (Math.round(parseFloat(m) * 10) / 10).toString());

function hash(s) {
  let h = 2166136261;
  for (const ch of s) h = Math.imul(h ^ ch.charCodeAt(0), 16777619);
  return (h >>> 0) % 2147483647 || 1;
}

function rrect(x, y, w, h, r) {
  r = Math.min(r, w / 2, h / 2);
  return `M${x + r} ${y} H${x + w - r} Q${x + w} ${y} ${x + w} ${y + r} V${y + h - r} Q${x + w} ${y + h} ${x + w - r} ${y + h} H${x + r} Q${x} ${y + h} ${x} ${y + h - r} V${y + r} Q${x} ${y} ${x + r} ${y} Z`;
}

class D {
  constructor(w, h, id = 'fig') {
    this.w = w; this.h = h; this.seed = hash(id); this.n = 0;
    this.back = []; this.els = []; this.front = [];
  }

  _opts(o = {}) {
    this.n += 1;
    return {
      seed: this.seed + this.n * 7, roughness: o.rough ?? 0.75, bowing: o.bow ?? 0.6,
      stroke: o.stroke ?? C.ink, strokeWidth: o.sw ?? 1.25,
      fill: o.fill, fillStyle: o.fs ?? 'solid', hachureGap: o.gap ?? 5, fillWeight: o.fw ?? 0.7,
      hachureAngle: o.angle ?? -41, disableMultiStroke: o.single ?? false,
      strokeLineDash: o.dash, preserveVertices: true,
    };
  }

  _emit(drawable, layer = this.els, extra = '') {
    for (const p of gen.toPaths(drawable)) {
      const fillAttr = p.fill && p.fill !== 'none' ? `fill="${p.fill}"` : 'fill="none"';
      const dash = drawable.options.strokeLineDash ? ` stroke-dasharray="${drawable.options.strokeLineDash.join(' ')}"` : '';
      layer.push(`<path d="${r1(p.d)}" stroke="${p.stroke}" stroke-width="${p.strokeWidth}" ${fillAttr}${dash} stroke-linecap="round" stroke-linejoin="round"${extra}/>`);
    }
  }

  path(d, o = {}) { this._emit(gen.path(d, this._opts(o)), o.layer); return this; }

  rect(x, y, w, h, o = {}) { return this.path(rrect(x, y, w, h, o.r ?? 8), o); }

  // plain filled rectangle without a rough outline, for bars and highlights
  fillRect(x, y, w, h, fill, o = {}) {
    (o.layer ?? this.back).push(`<rect x="${x}" y="${y}" width="${w}" height="${h}" rx="${o.r ?? 0}" fill="${fill}" opacity="${o.op ?? 1}"/>`);
    return this;
  }

  line(x1, y1, x2, y2, o = {}) { return this.path(`M${x1} ${y1} L${x2} ${y2}`, { single: true, ...o }); }

  lines(pts, o = {}) { return this.path('M' + pts.map((p) => p.join(' ')).join(' L'), { single: true, ...o }); }

  circle(cx, cy, d, o = {}) { this._emit(gen.circle(cx, cy, d, this._opts(o)), o.layer); return this; }

  ellipse(cx, cy, w, h, o = {}) { this._emit(gen.ellipse(cx, cy, w, h, this._opts(o)), o.layer); return this; }

  _head(x, y, ang, color, size = 8) {
    const a1 = ang + Math.PI - 0.42, a2 = ang + Math.PI + 0.42;
    const p = `M${(x + size * Math.cos(a1)).toFixed(1)} ${(y + size * Math.sin(a1)).toFixed(1)} L${x.toFixed(1)} ${y.toFixed(1)} L${(x + size * Math.cos(a2)).toFixed(1)} ${(y + size * Math.sin(a2)).toFixed(1)}`;
    this.els.push(`<path d="${p}" stroke="${color}" stroke-width="1.5" fill="none" stroke-linecap="round" stroke-linejoin="round"/>`);
  }

  arrow(x1, y1, x2, y2, o = {}) {
    const color = o.color ?? C.ink2;
    this.line(x1, y1, x2, y2, { stroke: color, sw: o.sw ?? 1.3, dash: o.dash });
    this._head(x2, y2, Math.atan2(y2 - y1, x2 - x1), color, o.head ?? 8);
    if (o.both) this._head(x1, y1, Math.atan2(y1 - y2, x1 - x2), color, o.head ?? 8);
    return this;
  }

  // quadratic arrow bending by `bend` pixels to the left of the direction of travel
  carrow(x1, y1, x2, y2, bend = 30, o = {}) {
    const color = o.color ?? C.ink2;
    const mx = (x1 + x2) / 2, my = (y1 + y2) / 2, dx = x2 - x1, dy = y2 - y1, len = Math.hypot(dx, dy) || 1;
    const cx = mx + (-dy / len) * bend, cy = my + (dx / len) * bend;
    this.path(`M${x1} ${y1} Q${cx} ${cy} ${x2} ${y2}`, { stroke: color, sw: o.sw ?? 1.3, single: true, dash: o.dash });
    this._head(x2, y2, Math.atan2(y2 - cy, x2 - cx), color, o.head ?? 8);
    return this;
  }

  // orthogonal elbow arrow through the given waypoints
  elbow(pts, o = {}) {
    const color = o.color ?? C.ink2;
    this.lines(pts, { stroke: color, sw: o.sw ?? 1.3, dash: o.dash });
    const [a, b] = pts.slice(-2);
    this._head(b[0], b[1], Math.atan2(b[1] - a[1], b[0] - a[0]), color, o.head ?? 8);
    return this;
  }

  text(x, y, s, o = {}) {
    const cls = o.cls ?? 'lbl';
    const anchor = o.a ?? 'middle';
    const lines = String(s).split('\n');
    const lh = o.lh ?? ({ lbl: 15, sm: 13.5, xs: 12, ttl: 16, mono: 14, cap: 12, hand: 18, big: 30, num: 22 }[cls] ?? 15);
    const y0 = o.vc ? y - ((lines.length - 1) * lh) / 2 : y;
    const fill = o.color ? ` fill="${o.color}"` : '';
    const weight = o.bold ? ' font-weight="620"' : '';
    const rot = o.rot ? ` transform="rotate(${o.rot} ${x} ${y})"` : '';
    const spans = lines.map((l, i) => `<tspan x="${x}" y="${(y0 + i * lh).toFixed(1)}">${fmt(l)}</tspan>`).join('');
    (o.layer ?? this.front).push(`<text class="${cls}" text-anchor="${anchor}" dominant-baseline="middle"${fill}${weight}${rot}>${spans}</text>`);
    return this;
  }

  mono(x, y, s, o = {}) { return this.text(x, y, s, { cls: 'mono', ...o }); }

  hand(x, y, s, o = {}) { return this.text(x, y, s, { cls: 'hand', color: C.acc, ...o }); }

  cap(x, y, s) { return this.text(x, y, s.toUpperCase(), { cls: 'cap', a: 'start' }); }

  // box with a centered label and optional small line under it
  box(x, y, w, h, label, o = {}) {
    const fill = o.fill ?? (o.accent ? C.accSoft : o.sky ? C.skySoft : o.olive ? C.oliveSoft : o.ghost ? 'none' : C.card);
    const stroke = o.stroke ?? (o.accent ? C.acc : o.sky ? C.sky : o.olive ? C.olive : o.ghost ? C.line : C.ink);
    this.rect(x, y, w, h, { fill, stroke, r: o.r ?? 9, sw: o.sw, dash: o.dash, fs: o.fs, rough: o.rough });
    if (label != null) {
      const ly = o.sub ? y + h / 2 - 8 : y + h / 2;
      this.text(x + w / 2, ly, label, { cls: o.cls ?? (o.monoLabel ? 'mono' : 'lbl'), vc: true, bold: o.bold, color: o.ghost ? C.gray : undefined });
      if (o.sub) this.text(x + w / 2, y + h / 2 + 11, o.sub, { cls: 'xs', vc: true });
    }
    return this;
  }

  // a row of small cells, e.g. a list of jobs or tokens
  chips(x, y, items, o = {}) {
    const cw = o.w ?? 46, ch = o.h ?? 28, gap = o.gap ?? 6;
    items.forEach((it, i) => {
      const t = typeof it === 'string' || typeof it === 'number' ? { t: it } : it;
      const cx = x + i * (cw + gap);
      this.rect(cx, y, cw, ch, { fill: t.fill ?? (t.acc ? C.accSoft : t.sky ? C.skySoft : t.ghost ? 'none' : C.white), stroke: t.acc ? C.acc : t.sky ? C.sky : t.ghost ? C.line : C.ink2, r: 6, sw: 1.1, dash: t.dash });
      this.text(cx + cw / 2, y + ch / 2, t.t, { cls: o.cls ?? 'mono', color: t.ghost ? C.gray : undefined });
    });
    return this;
  }

  brace(x1, x2, y, label, o = {}) {
    const d = o.up ? -8 : 8;
    this.path(`M${x1} ${y} Q${x1} ${y + d} ${x1 + 8} ${y + d} L${(x1 + x2) / 2 - 6} ${y + d} Q${(x1 + x2) / 2} ${y + d} ${(x1 + x2) / 2} ${y + 2 * d} Q${(x1 + x2) / 2} ${y + d} ${(x1 + x2) / 2 + 6} ${y + d} L${x2 - 8} ${y + d} Q${x2} ${y + d} ${x2} ${y}`, { stroke: o.color ?? C.gray, sw: 1.1, single: true });
    if (label) this.text((x1 + x2) / 2, y + 2 * d + (o.up ? -10 : 12), label, { cls: o.cls ?? 'sm', color: o.color });
    return this;
  }

  // axes with ticks; returns mapping functions
  axes(x, y, w, h, o = {}) {
    const [x0, x1] = o.xr, [y0, y1] = o.yr;
    const X = (v) => x + ((v - x0) / (x1 - x0)) * w;
    const Y = (v) => y + h - ((v - y0) / (y1 - y0)) * h;
    for (const t of o.yt ?? []) {
      this.line(x, Y(t), x + w, Y(t), { stroke: C.faint, sw: 0.9, rough: 0.3 });
      this.text(x - 8, Y(t), o.yf ? o.yf(t) : t, { cls: 'xs', a: 'end' });
    }
    for (const t of o.xt ?? []) this.text(X(t), y + h + 14, o.xf ? o.xf(t) : t, { cls: 'xs' });
    this.line(x, y + h, x + w, y + h, { stroke: C.ink2, sw: 1.2 });
    this.line(x, y, x, y + h, { stroke: C.ink2, sw: 1.2 });
    if (o.xl) this.text(x + w / 2, y + h + 32, o.xl, { cls: 'sm' });
    if (o.yl) this.text(x - 46, y + h / 2, o.yl, { cls: 'sm', rot: -90 });
    return { X, Y };
  }

  dot(x, y, o = {}) {
    this.front.push(`<circle cx="${x}" cy="${y}" r="${o.r ?? 3.6}" fill="${o.fill ?? C.acc}" stroke="${o.stroke ?? C.white}" stroke-width="1.2"/>`);
    return this;
  }

  raw(s, layer = this.els) { layer.push(s); return this; }

  svg(label = '') {
    return `<svg viewBox="0 0 ${this.w} ${this.h}" class="fig-svg" role="img" aria-label="${esc(label)}" xmlns="http://www.w3.org/2000/svg">${this.back.join('')}${this.els.join('')}${this.front.join('')}</svg>`;
  }
}

// light inline formatting inside figure labels: **bold**, `mono`, _{sub}, ^{sup}
function fmt(s) {
  let out = esc(s);
  out = out.replace(/\*\*(.+?)\*\*/g, '<tspan font-weight="640">$1</tspan>');
  out = out.replace(/`(.+?)`/g, '<tspan class="mono-in">$1</tspan>');
  out = out.replace(/_\{(.+?)\}/g, '<tspan baseline-shift="sub" font-size="75%">$1</tspan>');
  out = out.replace(/\^\{(.+?)\}/g, '<tspan baseline-shift="super" font-size="75%">$1</tspan>');
  return out;
}

module.exports = { D, C, esc };
