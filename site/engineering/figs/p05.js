const { D, C } = require('../lib/draw');

const step = (d, x, y, w, h, t, o = {}) => d.box(x, y, w, h, t, o);

// sequence diagram: actors with lifelines, arrows between them, state notes on the middle lifeline
function seq(d, xs, names, top, bottom) {
  names.forEach((n, i) => {
    d.box(xs[i] - 70, 12, 140, 34, n, { bold: true, accent: i === 1 });
    d.line(xs[i], 46, xs[i], bottom, { stroke: C.line, dash: [4, 4], sw: 1 });
  });
}
function msg(d, xs, y, from, to, label, o = {}) {
  const a = xs[from] + (xs[to] > xs[from] ? 6 : -6), b = xs[to] + (xs[to] > xs[from] ? -6 : 6);
  const col = o.acc ? C.acc : o.ok ? C.olive : C.ink2;
  if (o.lost) {
    const mid = (a + b) / 2;
    d.arrow(a, y, mid, y, { color: col, dash: [5, 4], head: 0.1 });
    d.line(mid - 6, y - 7, mid + 6, y + 7, { stroke: C.acc, sw: 2 }); d.line(mid + 6, y - 7, mid - 6, y + 7, { stroke: C.acc, sw: 2 });
  } else d.arrow(a, y, b, y, { color: col, dash: o.dash });
  d.text((a + b) / 2, y - 12, label, { cls: 'mono', color: o.acc ? C.acc : o.ok ? C.olive : undefined });
  if (o.note) {
    const nx = xs[1];
    d.rect(nx - 150, y + 8, 300, 34, { fill: o.acc ? C.accSoft : C.white, stroke: o.acc ? C.acc : C.ink2, r: 7, sw: 1 });
    d.text(nx, y + 25, o.note, { cls: 'xs', vc: true });
  }
}

module.exports = {
  idem() {
    const d = new D(860, 280, 'idem');
    d.box(20, 90, 150, 60, 'SubmitJob', { bold: true, sub: 'key = order-9917' });
    d.arrow(170, 120, 240, 120, {});
    d.box(240, 90, 190, 60, 'INSERT ... ON CONFLICT\nDO NOTHING', { cls: 'sm', fill: C.white });
    d.arrow(430, 100, 520, 50, { color: C.olive }); d.arrow(430, 120, 520, 120, { color: C.ink2 }); d.arrow(430, 140, 520, 200, { color: C.acc });
    d.box(520, 22, 320, 54, 'row returned: new job', { olive: true, sub: 'deduplicated = false' });
    d.box(520, 92, 320, 56, 'no row: load existing by key\nsame kind, payload, max_attempts', { cls: 'sm', fill: C.white });
    d.box(520, 172, 320, 54, 'different request', { fill: C.white, stroke: C.acc, sub: 'ALREADY_EXISTS / IDEMPOTENCY_KEY_REUSED' });
    d.text(440, 108, '', {});
    d.hand(680, 252, 'same request: original job returned, deduplicated = true', { a: 'middle', color: C.olive });
    return d;
  },

  skip() {
    const d = new D(880, 340, 'skip');
    const rows = ['#40', '#41', '#42', '#43', '#44'];
    const col = (x, title, lockedBy, takeMap, acc) => {
      d.text(x + 100, 28, title, { cls: 'ttl', color: acc ? C.acc : C.ink });
      rows.forEach((r, i) => {
        const y = 44 + i * 40;
        const who = takeMap[i];
        d.rect(x, y, 200, 32, { fill: who ? (acc ? C.accSoft : C.card) : C.white, stroke: who ? (acc ? C.acc : C.ink) : C.line, r: 6 });
        d.mono(x + 28, y + 16, r, {});
        d.text(x + 140, y + 16, who ?? 'free', { cls: 'sm', color: who ? C.ink : C.gray });
      });
    };
    col(20, 'plain SELECT, then UPDATE', 0, ['A, B', 'C, D', null, null, null], false);
    col(300, 'FOR UPDATE (wait)', 0, ['A', 'B waits', 'C waits', 'D waits', null], false);
    col(580, 'FOR UPDATE SKIP LOCKED', 0, ['A', 'B', 'C', 'D', null], true);
    d.text(120, 270, 'A and B both own #40:\ndouble claim', { cls: 'sm', color: C.acc });
    d.text(400, 270, 'correct, but one lane:\neveryone queues', { cls: 'sm' });
    d.text(680, 270, 'correct and parallel:\neach takes the next free row', { cls: 'sm', color: C.olive });
    d.hand(440, 326, 'the price: best-effort order under contention', { a: 'middle' });
    return d;
  },

  claimsql() {
    const d = new D(880, 300, 'claimsql');
    step(d, 20, 40, 250, 150, null, { fill: C.card });
    d.text(145, 62, 'picked  (MATERIALIZED)', { cls: 'ttl' });
    d.mono(40, 96, 'WHERE queue = $1', { a: 'start' }); d.mono(40, 116, 'AND state = ready', { a: 'start' }); d.mono(40, 136, 'AND run_at <= now', { a: 'start' });
    d.mono(40, 160, 'ORDER BY run_at, id LIMIT n', { a: 'start' }); d.mono(40, 178, 'FOR UPDATE SKIP LOCKED', { a: 'start', color: C.acc });
    step(d, 315, 40, 250, 150, null, { fill: C.accFaint, stroke: C.acc });
    d.text(440, 62, 'claimed  (UPDATE)', { cls: 'ttl', color: C.acc });
    d.mono(335, 96, 'state   = running', { a: 'start' }); d.mono(335, 116, 'attempt = attempt + 1', { a: 'start' }); d.mono(335, 136, 'fence   = fence + 1', { a: 'start' });
    d.mono(335, 160, 'lease_until = now + 30 s', { a: 'start' }); d.mono(335, 178, 'RETURNING id, fence ...', { a: 'start', color: C.acc });
    step(d, 610, 40, 250, 150, null, { fill: C.card });
    d.text(735, 62, 'opened  (INSERT)', { cls: 'ttl' });
    d.mono(630, 100, 'INSERT INTO attempts', { a: 'start' }); d.mono(630, 120, '(job_id, fence, worker,', { a: 'start' }); d.mono(630, 140, ' claimed_at)', { a: 'start' });
    d.mono(630, 170, 'SELECT FROM claimed', { a: 'start', color: C.acc });
    d.arrow(270, 115, 315, 115, { color: C.acc }); d.arrow(565, 115, 610, 115, { color: C.acc });
    d.text(442, 230, 'one statement  ·  one round trip  ·  one transaction', { cls: 'sm' });
    d.text(442, 256, 'the attempt row is built from the update, so fences cannot disagree', { cls: 'hand', color: C.acc });
    return d;
  },

  priority() {
    const d = new D(860, 270, 'priority');
    d.box(20, 90, 150, 70, 'worker', { sub: '5 free slots\nqueues: emails, reports' });
    d.arrow(170, 110, 280, 70, { color: C.acc }); d.text(240, 62, '1. emails, n=5', { cls: 'sm', a: 'middle' });
    d.arrow(170, 150, 280, 190, { color: C.acc }); d.text(240, 200, '2. reports, n=2', { cls: 'sm', a: 'middle' });
    d.box(280, 40, 230, 60, 'emails: 3 ready', { fill: C.white, sub: 'takes 3, 2 slots left' });
    d.box(280, 160, 230, 60, 'reports: 40 ready', { fill: C.white, sub: 'takes 2' });
    d.arrow(510, 70, 610, 110, {}); d.arrow(510, 190, 610, 150, {});
    d.box(610, 90, 230, 80, 'response: 5 jobs', { accent: true, sub: 'sorted by (run_at, id)' });
    d.hand(430, 250, 'priority = order of queues, every probe is one exact seek', { a: 'middle' });
    return d;
  },

  leasetrade() {
    const d = new D(860, 320, 'leasetrade');
    const { X, Y } = d.axes(70, 30, 700, 240, { xr: [0, 65], yr: [0, 65], xt: [5, 15, 30, 60], yt: [0, 15, 30, 45, 60], xl: 'lease length (s)', yl: 'recovery after kill -9 (s)', yf: (v) => v + ' s' });
    d.lines([[X(0), Y(0)], [X(65), Y(65)]], { stroke: C.line, dash: [5, 4], sw: 1 });
    [[5, 4.1], [15, 14.1], [30, 29.6], [60, 59.3]].forEach(([l, r]) => { d.dot(X(l), Y(r)); d.text(X(l) + 10, Y(r) + 18, `${r} s`, { cls: 'mono', a: 'start' }); });
    d.lines([[X(5), Y(4.1)], [X(15), Y(14.1)], [X(30), Y(29.6)], [X(60), Y(59.3)]], { stroke: C.acc, sw: 2 });
    d.text(X(48), Y(20), 'false expiries under load:\n0 at every length', { cls: 'sm', color: C.olive });
    d.hand(X(14), Y(52), 'recovery is the lease,\nminus ~1 s', { a: 'middle' });
    return d;
  },

  hbbatch() {
    const d = new D(860, 270, 'hbbatch');
    d.cap(20, 20, 'per-job: 16 RPCs per round');
    d.box(20, 36, 110, 44, 'worker', {});
    for (let i = 0; i < 8; i++) d.arrow(130, 44 + (i % 4) * 8, 530, 40 + i * 5, { color: C.line, head: 5 });
    d.text(330, 100, '16 round trips, 16 transactions', { cls: 'sm' });
    d.box(530, 36, 120, 44, 'server + pg', {});
    d.cap(20, 150, 'batched: 1 RPC per worker');
    d.box(20, 166, 110, 44, 'worker', { accent: true });
    d.arrow(130, 188, 530, 188, { color: C.acc });
    d.mono(330, 174, '[(7,1) (9,3) (12,1) ...]', {});
    d.box(530, 166, 120, 44, 'server + pg', { accent: true });
    d.text(740, 188, '1 round trip\n1 statement', { cls: 'sm', color: C.acc });
    d.text(740, 60, 'E3: 373 RPC/s\n22.6% DB CPU', { cls: 'sm' });
    d.text(740, 230, 'E3: 4 RPC/s, 2.0% DB CPU', { cls: 'sm', color: C.acc });
    return d;
  },

  deadlock() {
    const d = new D(860, 300, 'deadlock');
    d.cap(20, 18, 'input order: they cross');
    d.box(20, 40, 110, 40, 'batch 1', {}); d.box(20, 100, 110, 40, 'batch 2', {});
    d.mono(150, 46, 'lock 7, then 9', { a: 'start' }); d.mono(150, 106, 'lock 9, then 7', { a: 'start' });
    d.rect(340, 40, 70, 100, { fill: C.white, stroke: C.ink, r: 8 });
    d.mono(375, 62, 'row 7', {}); d.mono(375, 118, 'row 9', {});
    d.arrow(130, 60, 340, 62, { color: C.sky }); d.arrow(130, 120, 340, 118, { color: C.acc });
    d.carrow(410, 70, 410, 110, -26, { color: C.sky }); d.carrow(410, 112, 410, 74, -26, { color: C.acc });
    d.text(560, 90, 'each waits for the other:\n40P01 deadlock', { cls: 'sm', color: C.acc });
    d.cap(20, 178, 'ORDER BY id FOR UPDATE: same direction');
    d.box(20, 198, 110, 40, 'batch 1', {}); d.box(20, 248, 110, 40, 'batch 2', {});
    d.mono(160, 218, 'lock 7, then 9', { a: 'start' }); d.mono(160, 268, 'waits for 7, then 9', { a: 'start' });
    d.rect(340, 198, 70, 90, { fill: C.white, stroke: C.ink, r: 8 });
    d.mono(375, 220, 'row 7', {}); d.mono(375, 266, 'row 9', {});
    d.text(560, 244, 'one simply queues behind\nthe other: no cycle', { cls: 'sm', color: C.olive });
    return d;
  },

  frozen() {
    const d = new D(880, 530, 'frozen');
    const xs = [110, 440, 770];
    seq(d, xs, ['Worker A', 'PostgreSQL', 'Worker B'], 46, 520);
    msg(d, xs, 90, 0, 1, 'Claim', { note: 'job 42 running, fence 1  ·  attempt (42,1) open' });
    d.box(40, 150, 140, 36, 'SIGSTOP: frozen', { ghost: true, cls: 'sm' });
    d.rect(290, 150, 300, 34, { fill: C.card, stroke: C.ink2, r: 7, sw: 1 });
    d.text(440, 167, 'lease passes, reaper: (42,1) expired, job ready', { cls: 'xs', vc: true });
    msg(d, xs, 240, 2, 1, 'Claim', { note: 'job 42 running, fence 2  ·  attempt (42,2) open' });
    msg(d, xs, 320, 2, 1, 'Complete(42, 2)', { note: 'job succeeded  ·  (42,2) succeeded' });
    d.box(40, 380, 140, 36, 'SIGCONT: wakes', { ghost: true, cls: 'sm' });
    msg(d, xs, 440, 0, 1, 'Complete(42, 1)', { acc: true, note: 'WHERE fence = 1 matches 0 rows; (42,1) = expired' });
    msg(d, xs, 500, 1, 0, 'STALE_FENCE', { acc: true });
    return d;
  },

  settletree() {
    const d = new D(880, 400, 'settletree');
    d.box(310, 14, 260, 46, 'UPDATE jobs WHERE id, fence,\nstate = running', { cls: 'sm', fill: C.white });
    d.arrow(440, 60, 440, 90, {}); d.text(500, 76, 'rows matched?', { cls: 'sm', a: 'start' });
    d.arrow(380, 108, 200, 140, { color: C.olive }); d.arrow(500, 108, 700, 140, { color: C.acc });
    d.text(260, 112, 'yes', { cls: 'sm', color: C.olive }); d.text(650, 112, 'no', { cls: 'sm', color: C.acc });
    d.box(60, 140, 280, 60, 'close the attempt row', { olive: true, sub: 'attempt closed too? OK, replayed = false' });
    d.text(200, 224, 'job matched but attempt did not?\nROLLBACK, ErrInternalInvariant', { cls: 'xs', color: C.acc });
    d.box(560, 140, 280, 46, 'SELECT outcome FROM attempts', { cls: 'sm', fill: C.white });
    const leaf = (x, t, sub, o) => d.box(x, 270, 164, 64, t, { ...o, sub, cls: 'sm' });
    d.arrow(620, 186, 432, 270, {}); d.arrow(700, 186, 612, 270, {}); d.arrow(780, 186, 790, 270, { color: C.acc });
    leaf(350, 'no row', 'NOT_FOUND', { fill: C.card });
    leaf(530, 'outcome == mine', 'OK, replayed = true', { olive: true });
    leaf(710, 'other outcome', 'STALE_FENCE', { fill: C.accSoft, stroke: C.acc });
    d.text(560, 372, 'outcome still NULL here is impossible: ROLLBACK, ErrInternalInvariant', { cls: 'xs', color: C.acc });
    return d;
  },

  backoff() {
    const d = new D(860, 330, 'backoff');
    const { X, Y } = d.axes(70, 30, 700, 240, { xr: [0, 6], yr: [0, 18], xt: [1, 2, 3, 4, 5], yt: [0, 4, 8, 12, 16], xl: 'attempt number', yl: 'delay (s)', yf: (v) => v + ' s' });
    [1, 2, 3, 4, 5].forEach((a) => {
      const c = Math.min(3600, 2 ** (a - 1));
      d.fillRect(X(a) - 22, Y(c), 44, Y(0) - Y(c), C.accSoft, { r: 3 });
      d.dot(X(a), Y(c));
      d.text(X(a), Y(c) - 14, `${c} s`, { cls: 'mono' });
      d.text(X(a), Y(c / 2) , `u=0.5\n${c / 2} s`, { cls: 'xs' });
    });
    d.text(300, 96, 'ceiling = min(cap, base * 2^(attempt-1))\nthe cap (1 h) first binds at attempt 13', { cls: 'sm' });
    d.hand(300, 52, 'a retry waits u * ceiling, u in [0,1)', { a: 'middle' });
    return d;
  },

  lostresp() {
    const d = new D(880, 640, 'lostresp');
    const xs = [110, 440, 770];
    seq(d, xs, ['Worker A', 'PostgreSQL', 'Worker B'], 46, 440);
    msg(d, xs, 90, 0, 1, 'Fail(42, 1)', { note: '(42,1) failed  ·  job ready' });
    msg(d, xs, 160, 1, 0, 'reply', { lost: true, acc: true });
    msg(d, xs, 220, 2, 1, 'Claim', { note: 'job running, fence 2' });
    msg(d, xs, 290, 2, 1, 'Complete(42, 2)', { note: '(42,2) succeeded  ·  job succeeded' });
    msg(d, xs, 360, 0, 1, 'Fail(42, 1)  (retry)', { acc: true, note: 'job update: 0 rows. lookup (42,1): failed' });
    msg(d, xs, 424, 1, 0, 'OK, replayed = true', { ok: true });
    d.rect(40, 470, 400, 150, { fill: C.card, stroke: C.acc, r: 10 });
    d.text(240, 492, 'old design: settled_fence column', { cls: 'ttl', color: C.acc });
    d.text(240, 530, 'settled_fence is 2, not 1', { cls: 'sm' });
    d.mono(240, 560, 'STALE_FENCE', { color: C.acc });
    d.text(240, 592, 'wrong: the settlement did succeed', { cls: 'sm', color: C.acc });
    d.rect(460, 470, 380, 150, { fill: C.oliveSoft, stroke: C.olive, r: 10 });
    d.text(650, 492, 'attempts table: one row per claim', { cls: 'ttl', color: C.olive });
    d.text(650, 530, 'lookup (42, 1): outcome = failed', { cls: 'sm' });
    d.mono(650, 560, 'OK, replayed = true', { color: C.olive });
    d.text(650, 592, 'right, however many attempts came after', { cls: 'sm', color: C.olive });
    return d;
  },
};
