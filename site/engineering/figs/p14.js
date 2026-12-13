const { D, C } = require('../lib/draw');

// bar chart with optional min to max whiskers; every value is passed in from the benchmark report
function bars(id, o) {
  const W = o.w ?? 880, H = o.h ?? 330;
  const d = new D(W, H, id);
  const px = o.px ?? 100, py = 40, pw = W - px - 40, ph = H - py - 70;
  const { Y } = d.axes(px, py, pw, ph, { xr: [0, 1], yr: [0, o.max], yt: o.yt, yl: o.yl, yf: o.yf });
  const n = o.items.length, slot = pw / n, bw = Math.min(90, slot * 0.5);
  o.items.forEach((it, i) => {
    const cx = px + slot * (i + 0.5);
    d.rect(cx - bw / 2, Y(it.v), bw, Y(0) - Y(it.v), { fill: it.acc ? C.accSoft : it.sky ? C.skySoft : C.card, stroke: it.acc ? C.acc : it.sky ? C.sky : C.ink2, r: 3 });
    const top = it.hi ?? it.v;
    if (it.lo != null) {
      d.line(cx, Y(it.lo), cx, Y(it.hi), { stroke: C.ink, sw: 1.2 });
      d.line(cx - 7, Y(it.lo), cx + 7, Y(it.lo), { stroke: C.ink, sw: 1.2 });
      d.line(cx - 7, Y(it.hi), cx + 7, Y(it.hi), { stroke: C.ink, sw: 1.2 });
    }
    d.mono(cx, Y(top) - 12, it.t ?? String(it.v), { color: it.acc ? C.acc : C.ink });
    d.text(cx, py + ph + 18, it.label, { cls: 'sm' });
    if (it.note) d.text(cx, py + ph + 36, it.note, { cls: 'xs' });
  });
  if (o.xl) d.text(px + pw / 2, H - 10, o.xl, { cls: 'sm' });
  if (o.cap) d.cap(20, 16, o.cap);
  return d;
}

module.exports = {
  e1() {
    return bars('e1', { max: 3500, yt: [0, 1000, 2000, 3000], yl: 'jobs per second', xl: 'workers, 8 slots each', cap: 'E1: drain rate of a 10,000 job backlog, one schedulerd (bars: median, whiskers: min to max)',
      items: [
        { label: '1', v: 1796, lo: 1746, hi: 1960, note: 'p99 4.1 ms' },
        { label: '4', v: 2425, lo: 2242, hi: 2471, note: 'p99 4.6 ms' },
        { label: '16', v: 2790, lo: 2513, hi: 3281, note: 'p99 7.8 ms', acc: true },
        { label: '64', v: 2530, lo: 2317, hi: 2741, note: 'p99 7.4 ms' },
      ] });
  },
  e2() {
    return bars('e2', { max: 3600, yt: [0, 1000, 2000, 3000], yl: 'jobs per second', xl: 'claim batch size (max_jobs)', cap: 'E2: 8 claim loops, 10,000 job backlog (whiskers: min to max)',
      items: [
        { label: '1', v: 1750, lo: 1596, hi: 1957, note: 'DB CPU 137%' },
        { label: '10', v: 3003, lo: 2883, hi: 3039, note: 'DB CPU 116%', acc: true },
        { label: '50', v: 2984, lo: 2837, hi: 3537, note: 'DB CPU 120%', acc: true },
        { label: '200', v: 2415, lo: 799, hi: 2567, note: 'DB CPU 98%' },
      ] });
  },
  e3() {
    const d = new D(880, 300, 'e3');
    const panel = (x, title, a, b, max, fmtA, fmtB, unit) => {
      d.text(x + 150, 52, title, { cls: 'ttl' });
      const base = 246, hgt = 150, bw = 80;
      d.line(x, base, x + 300, base, { stroke: C.ink2, sw: 1.2 });
      [[x + 80, a, C.card, C.ink2, 'per job', fmtA], [x + 220, b, C.accSoft, C.acc, 'per worker batch', fmtB]].forEach(([cx, v, f, s, lab, t]) => {
        const h = Math.max(3, (v / max) * hgt);
        d.rect(cx - bw / 2, base - h, bw, h, { fill: f, stroke: s, r: 3 });
        d.mono(cx, base - h - 12, t, { color: s === C.acc ? C.acc : C.ink });
        d.text(cx, base + 18, lab, { cls: 'sm' });
      });
      d.text(x + 150, base + 40, unit, { cls: 'xs' });
    };
    panel(60, 'heartbeat RPCs per second', 373, 4, 373, '373', '4', '400 running jobs on 4 workers, lease 3 s');
    panel(500, 'database CPU', 22.6, 2.0, 22.6, '22.6%', '2.0%', 'percent of one core, same run');
    d.cap(20, 16, 'E3: one heartbeat per job against one batched heartbeat per worker');
    return d;
  },
  e4() {
    const d = new D(880, 340, 'e4');
    const { X, Y } = d.axes(100, 40, 680, 220, { xr: [0, 65], yr: [0, 65], xt: [0, 15, 30, 45, 60], yt: [0, 15, 30, 45, 60], xl: 'lease length (s)', yl: 'recovery after kill -9 (s)' });
    d.line(X(0), Y(0), X(65), Y(65), { stroke: C.gray, dash: [5, 4], sw: 1.2 });
    d.text(X(44), Y(30), 'dashed line: recovery = lease', { cls: 'xs', color: C.gray, a: 'start' });
    const pts = [[5, 4.1], [15, 14.1], [30, 29.6], [60, 59.3]];
    d.lines(pts.map(([x, y]) => [X(x), Y(y)]), { stroke: C.acc, sw: 2.4 });
    pts.forEach(([x, y]) => { d.dot(X(x), Y(y), { fill: C.acc }); d.mono(X(x) - 10, Y(y) - 16, `${y} s`, { a: 'end', color: C.acc }); });
    d.cap(20, 16, 'E4: the worker was killed 1 s after its jobs started, so recovery is the lease minus about a second');
    d.text(440, 322, 'false expiries under a 200 ms job load: 0 at every lease length', { cls: 'sm' });
    return d;
  },
  e5() {
    return bars('e5', { max: 3500, yt: [0, 1000, 2000, 3000], yl: 'jobs per second', xl: 'schedulerd instances, 16 workers', cap: 'E5: more instances lowered throughput on 4 cores (whiskers: min to max)',
      items: [
        { label: '1', v: 2764, lo: 2724, hi: 2919, note: 'claim statement 17.0 ms', acc: true },
        { label: '2', v: 2370, lo: 2367, hi: 2732, note: 'claim statement 19.2 ms' },
        { label: '4', v: 2165, lo: 1951, hi: 2398, note: 'claim statement 18.3 ms' },
      ] });
  },
  e7() {
    return bars('e7', { max: 3600, yt: [0, 1000, 2000, 3000], yl: 'jobs per second', cap: 'E7: 4 workers, 8 slots, 20 ms handler, submits at twice capacity for 20 s',
      items: [
        { label: 'nominal capacity', v: 1600, t: '1600' },
        { label: 'submitted', v: 3200, t: '3200', sky: true },
        { label: 'completed', v: 1023, lo: 1006, hi: 1035, t: '1023', acc: true, note: '64% of nominal' },
        { label: 'queue growth', v: 2180, lo: 2166, hi: 2195, t: '2180', note: 'dispatch p99 13.5 s' },
      ] });
  },
  e10() {
    return bars('e10', { max: 52000, yt: [0, 10000, 20000, 30000, 40000, 50000], yl: 'claims per second', cap: 'E10: the cost of the attempts row on the raw claim path (whiskers: min to max)', w: 880, h: 320, px: 110,
      items: [
        { label: 'normal build', v: 39733, lo: 35856, hi: 40211, t: '39733', acc: true, note: 'attempts row per claim' },
        { label: 'insert disabled', v: 45527, lo: 44870, hi: 48287, t: '45527', note: 'bench-only, breaks invariants' },
      ] });
  },
};
