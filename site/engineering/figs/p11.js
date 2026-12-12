const { D, C } = require('../lib/draw');

module.exports = {
  layers() {
    const d = new D(860, 330, 'layers');
    const L = [['cmd/schedulerd', 'wiring, flags, signals', false], ['internal/server', 'gRPC handlers, validation, error mapping, interceptors', false], ['internal/scheduler', 'reaper, materializer, retention, gauges, wakeup hub', false], ['internal/store', 'ALL SQL, the only importer of pgx; sentinel errors', true]];
    L.forEach(([t, sub, acc], i) => {
      const y = 20 + i * 70;
      d.box(40, y, 500, 54, t, { accent: acc, bold: true, sub });
      if (i < 3) d.arrow(290, y + 54, 290, y + 70, { head: 6 });
    });
    d.box(600, 20, 230, 54, 'internal/config', { ghost: true, sub: 'flags, env, validation' });
    d.box(600, 90, 230, 54, 'internal/metrics', { ghost: true, sub: 'registry, /metrics, pprof' });
    d.box(600, 160, 230, 54, 'internal/clock, backoff', { ghost: true, sub: 'Clock, Rand, jitter' });
    d.box(600, 230, 230, 54, 'PostgreSQL 18', { fill: C.white, sub: 'pgx pool' });
    d.arrow(540, 257, 600, 257, { color: C.acc });
    d.hand(300, 318, 'arrows point down only, interfaces are defined by the consumer', { a: 'middle' });
    return d;
  },

  errormap() {
    const d = new D(880, 340, 'errormap');
    const left = [['ErrNotFound', 0], ['ErrStaleFence', 1], ['ErrNotCancellable', 2], ['ErrIdempotencyConflict', 3], ['ErrInternalInvariant', 4], ['ErrUnavailable', 5]];
    const right = [['NOT_FOUND', 'NOT_FOUND'], ['FAILED_PRECONDITION', 'STALE_FENCE'], ['FAILED_PRECONDITION', 'NOT_CANCELLABLE'], ['ALREADY_EXISTS', 'IDEMPOTENCY_KEY_REUSED'], ['INTERNAL', 'INVARIANT'], ['UNAVAILABLE', 'STORE_UNAVAILABLE']];
    d.text(150, 16, 'store sentinel error', { cls: 'ttl' }); d.text(560, 16, 'gRPC code', { cls: 'ttl' }); d.text(780, 16, 'ErrorInfo.reason', { cls: 'ttl' });
    left.forEach(([n], i) => {
      const y = 36 + i * 48;
      const acc = n === 'ErrStaleFence' || n === 'ErrInternalInvariant';
      d.box(30, y, 240, 36, n, { cls: 'mono', accent: acc });
      d.arrow(270, y + 18, 440, y + 18, { color: acc ? C.acc : C.ink2, head: 6 });
      d.box(440, y, 200, 36, right[i][0], { cls: 'mono', fill: C.white, stroke: acc ? C.acc : C.ink2 });
      d.box(660, y, 200, 36, right[i][1], { cls: 'xs', fill: C.card });
    });
    return d;
  },

  shutdownorder() {
    const d = new D(880, 250, 'shutdownorder');
    const s = [['SIGTERM', 'root context cancelled'], ['HTTP listener', 'shutdown: /readyz stops'], ['hub.Close', 'long-polls return empty at once'], ['GracefulStop', 'drain in-flight RPCs, 15 s then Stop'], ['loops stop', 'errgroup ends'], ['pool.Close', 'process exits']];
    s.forEach(([t, sub], i) => {
      const x = 14 + i * 144;
      d.box(x, 70, 128, 50, t, { accent: i === 2, bold: true, cls: 'sm' });
      d.text(x + 64, 144, sub, { cls: 'xs' });
      d.text(x + 64, 56, String(i + 1), { cls: 'num', color: i === 2 ? C.acc : C.ink2 });
      if (i < 5) d.arrow(x + 128, 95, x + 144, 95, { head: 5 });
    });
    d.hand(440, 214, 'close the hub before draining, or every shutdown waits out the 30 s long-poll', { a: 'middle' });
    return d;
  },

  dashmap() {
    const d = new D(880, 420, 'dashmap');
    const tile = (x, y, w, h, t, acc) => d.box(x, y, w, h, t, { fill: acc ? C.oliveSoft : C.card, stroke: acc ? C.olive : C.ink2, cls: 'sm' });
    ['Invariant violations', 'Ready jobs', 'Running jobs', 'Dead jobs'].forEach((t, i) => tile(20 + i * 212, 14, 200, 64, t, i === 0));
    const row = (y, a, b) => { tile(20, y, 418, 100, a); tile(442, y, 418, 100, b); };
    row(92, 'Queue depth by state', 'Dispatch delay p50 / p99');
    row(204, 'Claims, completions, submits per second', 'Lease expiries');
    row(316, 'Settlements: stale rejects vs replays   ·   Retries and dead   ·   Worker slot saturation   ·   DB pool acquire time', '');
    d.rect(20, 316, 840, 90, { fill: C.card, stroke: C.ink2, r: 8 });
    ['Settle rejects vs replays', 'Retries and dead', 'Slot saturation', 'Pool acquire'].forEach((t, i) => d.text(125 + i * 210, 361, t, { cls: 'sm' }));
    return d;
  },
};
