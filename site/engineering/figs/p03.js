const { D, C } = require('../lib/draw');

module.exports = {
  jobscols() {
    const d = new D(880, 320, 'jobscols');
    const groups = [
      ['Identity (immutable)', ['id', 'queue', 'kind', 'payload'], false],
      ['Timing', ['run_at', 'created_at', 'finished_at'], false],
      ['Protocol', ['state', 'fence', 'attempt', 'lease_owner', 'lease_until'], true],
      ['Retry bookkeeping', ['max_attempts', 'release_count', 'last_error'], false],
      ['Origin', ['idempotency_key', 'schedule_id', 'fire_at'], false],
      ['Outcome', ['result'], false],
    ];
    const pos = [[14, 14], [300, 14], [586, 14], [14, 158], [300, 158], [586, 158]];
    groups.forEach(([t, cols, acc], i) => {
      const [x, y] = pos[i];
      d.rect(x, y, 276, 130, { fill: acc ? C.accFaint : C.card, stroke: acc ? C.acc : C.ink2, r: 12 });
      d.text(x + 138, y + 20, t, { cls: 'ttl', color: acc ? C.acc : C.ink });
      cols.forEach((c, k) => {
        const col = k % 2, row = Math.floor(k / 2);
        d.box(x + 12 + col * 130, y + 38 + row * 28, 122, 22, c, { fill: C.white, stroke: acc ? C.acc : C.ink2, cls: 'mono', r: 5, sw: 1 });
      });
    });
    d.hand(440, 308, 'the orange group carries the whole protocol', { a: 'middle' });
    return d;
  },

  attempts() {
    const d = new D(820, 260, 'attempts');
    d.cap(14, 20, 'attempts rows for job 42, in order of creation');
    const hdr = ['job_id', 'fence', 'worker', 'claimed_at', 'outcome', 'settled_at'];
    const xs = [30, 110, 190, 310, 470, 620];
    d.rect(14, 34, 792, 150, { fill: C.white, stroke: C.ink, r: 10 });
    hdr.forEach((h, i) => d.text(xs[i], 54, h, { cls: 'xs', a: 'start' }));
    d.line(14, 66, 806, 66, { stroke: C.ink2, sw: 1 });
    const rows = [
      ['42', '1', 'worker-1', '17:01:29.418', 'expired', '17:02:01.007', false],
      ['42', '2', 'worker-2', '17:02:01.020', 'failed', '17:02:03.311', false],
      ['42', '3', 'worker-2', '17:02:06.140', 'succeeded', '17:02:07.955', true],
    ];
    rows.forEach((r, k) => {
      const y = 92 + k * 34;
      if (r[6]) d.fillRect(18, y - 15, 784, 30, C.accSoft, { r: 6 });
      r.slice(0, 6).forEach((c, i) => d.mono(xs[i], y, c, { a: 'start', color: r[6] && i === 4 ? C.acc : undefined }));
    });
    d.line(14, 200, 806, 200, { stroke: C.line, dash: [4, 4] });
    d.text(410, 222, 'PRIMARY KEY (job_id, fence)  ·  closed rows are frozen by trigger  ·  one success max', { cls: 'sm' });
    d.hand(690, 248, 'jobs.fence shows only the 3', { a: 'middle' });
    return d;
  },

  states() {
    const d = new D(880, 340, 'states');
    const w = 120, h = 46;
    d.box(100, 110, w, h, 'ready', { bold: true });
    d.box(380, 110, w, h, 'running', { accent: true, bold: true });
    d.box(690, 30, w, h, 'succeeded', { olive: true, bold: true });
    d.box(690, 190, w, h, 'dead', { bold: true });
    d.box(100, 250, w, h, 'cancelled', { ghost: true, bold: true });
    d.arrow(10, 133, 100, 133, { color: C.ink2 });
    d.text(52, 118, 'submit', { cls: 'xs' });
    d.arrow(220, 124, 380, 124, { color: C.ink2 });
    d.text(300, 108, 'claim, fence + 1', { cls: 'sm' });
    d.arrow(380, 146, 220, 146, { color: C.acc });
    d.text(300, 164, 'fail (retry) · expire · release', { cls: 'sm', color: C.acc });
    d.arrow(500, 120, 690, 62, { color: C.ink2 });
    d.text(620, 78, 'complete', { cls: 'sm', a: 'end' });
    d.arrow(500, 150, 690, 206, { color: C.acc });
    d.text(560, 196, 'exhausted or permanent', { cls: 'sm', color: C.acc, a: 'start' });
    d.elbow([[750, 236], [750, 322], [200, 322], [200, 160]], { color: C.gray, dash: [5, 4] });
    d.text(540, 336, 'RequeueDead (operator action, attempt reset to 0)', { cls: 'sm', color: C.gray });
    d.arrow(160, 156, 160, 250, { color: C.ink2 });
    d.text(150, 206, 'cancel\n(ready only)', { cls: 'sm', a: 'end' });
    d.hand(790, 120, 'terminal states\nhave finished_at', { a: 'middle' });
    return d;
  },

  counters() {
    const d = new D(860, 330, 'counters');
    const ev = ['submit', 'claim', 'release', 'claim', 'fail', 'claim', 'dead', 'requeue', 'claim', 'ok'];
    const fence = [0, 1, 1, 2, 2, 3, 3, 3, 4, 4];
    const att = [0, 1, 0, 1, 1, 2, 2, 0, 1, 1];
    const x0 = 60, dx = 80, yF = 120, yA = 220;
    const { X, Y } = d.axes(40, 28, 780, 250, { xr: [0, 9.5], yr: [0, 5], yt: [0, 1, 2, 3, 4], xt: [] });
    ev.forEach((e, i) => {
      const x = X(i + 0.4);
      d.text(x, 296, e, { cls: 'xs' });
    });
    const pts = (arr) => arr.map((v, i) => [X(i + 0.4), Y(v)]);
    d.lines(pts(fence), { stroke: C.acc, sw: 2.2 });
    d.lines(pts(att), { stroke: C.sky, sw: 2.2, dash: [6, 4] });
    pts(fence).forEach(([x, y]) => d.dot(x, y, { fill: C.acc }));
    pts(att).forEach(([x, y]) => d.dot(x, y, { fill: C.sky }));
    d.text(X(9.2) - 12, Y(4.5), 'fence: never down', { cls: 'sm', color: C.acc, a: 'end' });
    d.text(X(8.3), Y(0.45), 'attempt: refunded, reset', { cls: 'sm', color: C.sky, a: 'middle' });
    d.hand(X(2.0), Y(2.6), 'release refunds', { a: 'middle' });
    d.hand(X(7.9), Y(2.4), 'requeue resets', { a: 'middle' });
    return d;
  },

  claimindex() {
    const d = new D(860, 300, 'claimindex');
    d.cap(14, 20, 'jobs_claim  ON jobs (queue, run_at, id)  WHERE state = ready');
    const rows = [
      ['emails', '17:00:01', '#40'], ['emails', '17:00:03', '#41'], ['emails', '17:00:07', '#42'], ['emails', '17:00:09', '#45'],
      ['emails', '17:09:00', '#51'], ['reports', '17:00:02', '#43'], ['reports', '23:00:00', '#44'],
    ];
    const x = 30, w = 330;
    d.rect(x, 40, w, 230, { fill: C.white, stroke: C.ink, r: 10 });
    ['queue', 'run_at', 'id'].forEach((h, i) => d.text(x + 24 + i * 100, 58, h, { cls: 'xs', a: 'start' }));
    d.line(x, 68, x + w, 68, { stroke: C.ink2, sw: 1 });
    rows.forEach((r, k) => {
      const y = 90 + k * 24;
      const hit = k < 4;
      if (hit) d.fillRect(x + 4, y - 11, w - 8, 22, C.accSoft, { r: 5 });
      r.forEach((c, i) => d.mono(x + 24 + i * 100, y, c, { a: 'start', color: !hit && i === 1 ? C.gray : undefined }));
    });
    d.text(x + w / 2, 262, '', {});
    // now marker
    d.line(x + 4, 174, x + w - 4, 174, { stroke: C.acc, sw: 1.6, dash: [5, 3] });
    d.text(x + w + 12, 174, 'now = 17:00:10', { cls: 'sm', a: 'start', color: C.acc });
    // explain
    d.box(470, 44, 360, 60, '1. seek to (emails, -inf)', { fill: C.white, sub: 'equality column first' });
    d.box(470, 118, 360, 60, '2. walk forward in run_at order', { fill: C.white, sub: 'rows come out already sorted' });
    d.box(470, 192, 360, 60, '3. stop at run_at > now, or at LIMIT', { accent: true, sub: 'future rows are never touched' });
    d.arrow(650, 104, 650, 118, { head: 6 }); d.arrow(650, 178, 650, 192, { head: 6 });
    d.hand(250, 292, '#51 is in the index but never visited', { a: 'middle' });
    return d;
  },

  trigger() {
    const d = new D(840, 250, 'trigger');
    d.box(20, 40, 190, 70, 'buggy UPDATE', { fill: C.white, stroke: C.acc, cls: 'mono', sub: "state: succeeded -> ready" });
    d.arrow(210, 75, 300, 75, { color: C.acc });
    d.box(300, 30, 200, 90, 'jobs_enforce', { accent: true, bold: true, sub: 'BEFORE UPDATE trigger' });
    d.text(400, 148, "illegal transition\n'succeeded' -> 'ready'", { cls: 'sm' });
    d.arrow(500, 75, 580, 75, { color: C.acc });
    d.box(580, 40, 240, 70, 'SQLSTATE 23514', { fill: C.white, stroke: C.acc, cls: 'mono', sub: 'statement aborts, nothing written' });
    d.arrow(700, 110, 700, 160, { color: C.ink2 });
    d.box(540, 160, 280, 70, 'store maps to ErrInternalInvariant', { fill: C.card, sub: 'logs SQL + params, counts metric, never retries', cls: 'sm' });
    d.text(240, 220, 'client sees  INTERNAL / INVARIANT', { cls: 'mono' });
    d.arrow(540, 195, 400, 215, { color: C.ink2, head: 6 });
    return d;
  },

  clocks() {
    const d = new D(860, 290, 'clocks');
    const rows = [['worker A wall clock', '12:04:00', 'fast by 2 min', C.gray, 36], ['PostgreSQL now()', '12:02:00', 'the only clock that decides', C.acc, 110], ['worker B wall clock', '12:01:15', 'slow by 45 s', C.gray, 184]];
    rows.forEach(([t, v, n, col, y]) => {
      d.box(20, y, 190, 50, t, { accent: col === C.acc, ghost: col === C.gray, cls: 'sm' });
      d.mono(260, y + 25, v, { color: col === C.acc ? C.acc : C.ink2, cls: 'mono' });
      d.text(330, y + 25, n, { cls: 'sm', a: 'start', color: col === C.acc ? C.acc : C.gray });
    });
    d.rect(560, 24, 280, 240, { fill: C.card, stroke: C.ink, r: 12 });
    d.text(700, 46, 'what crosses the wire', { cls: 'ttl' });
    d.text(700, 80, 'worker -> server', { cls: 'sm' });
    d.mono(700, 100, 'Claim(max_jobs=3)', {});
    d.text(700, 136, 'server -> worker', { cls: 'sm' });
    d.mono(700, 156, 'lease = 30 s', { color: C.acc });
    d.text(700, 196, 'never a timestamp', { cls: 'sm', color: C.acc });
    d.text(700, 230, 'durations are skew-proof', { cls: 'hand', color: C.acc });
    return d;
  },

  t0() {
    const d = new D(860, 290, 't0');
    const X = (v) => v;
    d.line(30, 120, 820, 120, { stroke: C.ink2 });
    const pt = (x, lab, y, col) => { d.dot(x, 120, { fill: col ?? C.ink }); d.text(x, y, lab, { cls: 'sm', color: col }); };
    pt(50, 't0: worker\nrecords clock', 84, C.ink);
    pt(110, 'request\narrives', 156, C.gray);
    pt(150, 'server sets\nlease_until', 84, C.acc);
    pt(230, 'response\nreceived', 156, C.gray);
    d.line(50, 212, 610, 212, { stroke: C.sky, sw: 3 });
    d.line(150, 246, 710, 246, { stroke: C.acc, sw: 3 });
    d.dot(610, 212, { fill: C.sky }); d.dot(710, 246, { fill: C.acc });
    d.text(60, 198, 'worker local deadline = t0 + 30 s', { cls: 'sm', a: 'start', color: C.sky });
    d.text(160, 266, 'server lease_until = now() + 30 s', { cls: 'sm', a: 'start', color: C.acc });
    d.arrow(610, 206, 610, 124, { color: C.sky, head: 6, dash: [4, 3] });
    d.arrow(710, 240, 710, 124, { color: C.acc, head: 6, dash: [4, 3] });
    d.hand(660, 100, 'the worker stops first, always', { a: 'middle' });
    d.text(330, 40, 'round trip exaggerated: the gap between the two deadlines is the network delay', { cls: 'xs' });
    return d;
  },
};
