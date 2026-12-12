const { D, C } = require('../lib/draw');

module.exports = {
  longpoll() {
    const d = new D(880, 410, 'longpoll');
    const L = { w: 100, s: 330, h: 560, p: 790 };
    const names = [['w', 'worker'], ['s', 'schedulerd\nClaim handler'], ['h', 'hub'], ['p', 'PostgreSQL']];
    for (const [k, n] of names) {
      d.line(L[k], 62, L[k], 395, { stroke: C.line, dash: [4, 4], sw: 1 });
    }
    d.rect(235, 214, 420, 64, { fill: C.accFaint, stroke: C.acc, dash: [5, 4], r: 10, sw: 1 });
    d.text(445, 228, 'waiting: no database connection held', { cls: 'sm', color: C.acc });
    for (const [k, n] of names) d.box(L[k] - 70, 14, 140, 42, n, { bold: true, cls: 'lbl' });
    const msg = (a, b, y, t, o = {}) => {
      d.arrow(L[a], y, L[b], y, { color: o.color ?? C.ink2, dash: o.dash, head: 7 });
      d.text((L[a] + L[b]) / 2, y - 9, t, { cls: 'sm', color: o.tc });
    };
    msg('w', 's', 88, 'Claim(queues, wait = 30 s)');
    msg('s', 'h', 122, 'Subscribe(queues)', { color: C.sky, tc: C.sky });
    msg('s', 'p', 156, 'claim #1  (conn held)', { color: C.acc, tc: C.acc });
    msg('p', 's', 190, '0 rows, conn released', { dash: [4, 3] });
    msg('h', 's', 262, 'signal on channel (cap 1)', { color: C.sky, tc: C.sky });
    d.text(660, 250, 'or tick, timeout, shutdown', { cls: 'xs', a: 'start' });
    msg('s', 'p', 304, 'claim #2  (conn held)', { color: C.acc, tc: C.acc });
    msg('p', 's', 336, 'jobs, conn released', { dash: [4, 3] });
    msg('s', 'w', 372, 'ClaimResponse(jobs)');
    d.hand(135, 150, 'subscribe first,\nthen claim', { a: 'start' });
    return d;
  },

  hub() {
    const d = new D(880, 350, 'hub');
    const src = [['submit on this instance', false], ['reaper requeue', false], ['fail or release back to ready', false], ['ticker, 250 ms ±20%', true]];
    src.forEach(([t, acc], i) => {
      d.box(20, 30 + i * 70, 260, 50, t, { accent: acc, bold: acc });
      d.arrow(280, 55 + i * 70, 380, 140 + i * 18, { color: acc ? C.acc : C.ink2, head: 7 });
    });
    d.text(330, 20, 'Notify(queue)', { cls: 'sm' });
    d.text(330, 322, 'NotifyAll', { cls: 'sm', color: C.acc });
    d.rect(380, 90, 170, 160, { fill: C.white, stroke: C.ink, r: 12 });
    d.text(465, 112, 'Hub', { cls: 'ttl' });
    d.text(465, 170, 'queue name to set of\nwaiters, each with a\nchannel of capacity 1', { cls: 'xs' });
    d.text(465, 222, 'signals coalesce', { cls: 'sm' });
    const w = [['Claim, queue A', 70], ['Claim, queue A', 140], ['Claim, queue B', 210]];
    w.forEach(([t, y]) => { d.box(660, y, 190, 44, t, { sky: true }); d.arrow(550, 170, 660, y + 22, { color: C.sky, head: 7 }); });
    d.text(755, 52, 'waiting long-polls', { cls: 'cap' });
    d.hand(640, 300, 'the only way to hear\nanother instance', { a: 'start' });
    return d;
  },

  e9() {
    const d = new D(880, 360, 'e9');
    const { X, Y } = d.axes(120, 40, 640, 250, { xr: [0, 256], yr: [0, 1100], xt: [0, 64, 128, 192, 256], yt: [0, 250, 500, 750, 1000], xl: 'idle long-polling workers on one schedulerd', yl: 'DB statements / s' });
    const before = [[0, 6.2], [16, 71.8], [64, 268.6], [256, 1055.8]];
    const after = [[0, 6.2], [16, 10.3], [64, 10.3], [256, 10.3]];
    d.lines(before.map(([x, y]) => [X(x), Y(y)]), { stroke: C.acc, sw: 2.4 });
    d.lines(after.map(([x, y]) => [X(x), Y(y)]), { stroke: C.olive, sw: 2.4 });
    before.forEach(([x, y]) => d.dot(X(x), Y(y), { fill: C.acc }));
    after.forEach(([x, y]) => d.dot(X(x), Y(y), { fill: C.olive }));
    d.text(X(256) - 8, Y(1055.8) - 14, '1055.8', { cls: 'mono', a: 'end', color: C.acc });
    d.text(X(256) - 8, Y(10.3) - 14, '10.3', { cls: 'mono', a: 'end', color: C.olive });
    d.text(X(150), Y(560), 'before E8: every tick wakes every waiter,\neach re-runs its claim', { cls: 'sm', color: C.acc, a: 'start' });
    d.text(X(110), Y(120), 'after E8: one readiness query per tick', { cls: 'sm', color: C.olive, a: 'start' });
    return d;
  },

  slots() {
    const d = new D(880, 250, 'slots');
    const X = (m) => 70 + (m + 5) * 12.6;
    d.line(X(-5), 140, X(55), 140, { stroke: C.ink2, sw: 1.4 });
    const at = (m) => `02:${String(m).padStart(2, '0')}`;
    [0, 10, 20, 30, 40].forEach((m, i) => {
      d.dot(X(m), 140, { fill: C.acc, r: 6 });
      d.text(X(m), 120, `s${i}`, { cls: 'mono' });
      d.text(X(m), 164, at(m), { cls: 'xs' });
    });
    d.dot(X(50), 140, { fill: C.white, stroke: C.ink2, r: 6 });
    d.text(X(50), 120, 'next', { cls: 'mono', color: C.gray });
    d.text(X(50), 164, '02:50', { cls: 'xs' });
    d.line(X(47.5), 70, X(47.5), 200, { stroke: C.sky, sw: 2, dash: [5, 4] });
    d.text(X(47.5), 56, 'now 02:47:30', { cls: 'sm', color: C.sky });
    d.brace(X(0), X(40), 184, 'n = 5 slots owed');
    d.text(X(0), 80, 'next_fire_at = 02:00', { cls: 'sm', a: 'start' });
    d.text(X(40), 94, 'last = 02:40', { cls: 'sm', color: C.acc });
    d.cap(20, 24, 'a 10-minute schedule after a 47-minute outage');
    return d;
  },

  policies() {
    const d = new D(880, 270, 'policies');
    const rows = [['skip', [0, 0, 0, 0, 0], 'no job (n is not 1)'], ['fire_once', [0, 0, 0, 0, 1], 'one job, for 02:40'], ['catch_up', [1, 1, 1, 1, 1], 'five jobs, 02:00 to 02:40']];
    const lab = ['02:00', '02:10', '02:20', '02:30', '02:40'];
    d.cap(20, 22, 'policy');
    d.cap(170, 22, 'owed slots');
    d.cap(600, 22, 'result');
    rows.forEach(([name, mask, res], r) => {
      const y = 50 + r * 70;
      d.box(20, y, 120, 40, name, { monoLabel: true, bold: true });
      d.chips(170, y + 4, mask.map((m, i) => ({ t: lab[i], acc: !!m, ghost: !m })), { w: 72, h: 32, gap: 8, cls: 'xs' });
      d.arrow(560, y + 20, 600, y + 20, { color: C.ink2, head: 6 });
      d.box(600, y, 260, 40, res, { sub: 'next_fire_at = 02:50', accent: mask.some((m) => m) });
    });
    return d;
  },
};
