const { D, C } = require('../lib/draw');

module.exports = {
  workerarch() {
    const d = new D(880, 360, 'workerarch');
    d.rect(10, 10, 860, 340, { fill: C.card, stroke: C.line, dash: [5, 4], r: 14 });
    d.text(70, 30, 'pkg/worker', { cls: 'ttl' });
    d.box(30, 60, 200, 70, 'claim loop', { accent: true, bold: true, sub: 'waits on a free slot, takes all\nfree slots, records t0, Claim(n)' });
    d.box(30, 170, 200, 70, 'heartbeat loop', { accent: true, bold: true, sub: 'every lease/3, one batched RPC\nnew deadline = t_send + lease' });
    d.rect(290, 60, 250, 180, { fill: C.white, stroke: C.ink, r: 12 });
    d.text(415, 80, 'slot semaphore, capacity S', { cls: 'ttl' });
    d.chips(306, 98, ['job', 'job', 'job', 'job'], { w: 52, h: 26, gap: 6, cls: 'xs' });
    d.chips(306, 132, ['job', 'job', { t: 'free', ghost: true }, { t: 'free', ghost: true }], { w: 52, h: 26, gap: 6, cls: 'xs' });
    d.text(415, 184, 'each running job owns:', { cls: 'sm' });
    d.text(415, 206, 'one goroutine · one AfterFunc timer\nlocal deadline · lost / settling flags', { cls: 'xs' });
    d.box(600, 60, 250, 70, 'handler(ctx, job)', { bold: true, sub: 'ctx cancelled on lease loss' });
    d.box(600, 170, 250, 70, 'settle', { bold: true, sub: 'Complete / Fail / Release\nbackoff retries, give up at 2 x lease' });
    d.arrow(230, 95, 290, 95, { color: C.acc }); d.arrow(540, 95, 600, 95, { color: C.ink2 }); d.arrow(725, 130, 725, 170, { color: C.ink2 });
    d.arrow(230, 205, 290, 205, { color: C.acc, dash: [4, 3] });
    d.hand(440, 290, 'the only thing the claim loop waits on is a free slot', { a: 'middle' });
    d.text(440, 326, 'server: Claim / Heartbeat / Complete / Fail / Release', { cls: 'xs' });
    return d;
  },

  leasetimeline() {
    const d = new D(880, 300, 'leasetimeline');
    const X = (t) => 50 + t * 8.2; // seconds
    d.line(40, 220, 840, 220, { stroke: C.ink2 });
    for (let t = 0; t <= 90; t += 10) { d.line(X(t), 216, X(t), 224, { stroke: C.ink2, sw: 1 }); d.text(X(t), 238, `${t} s`, { cls: 'xs' }); }
    // deadline staircase: 0 -> 30, hb at 10 -> 40, hb at 20 -> 50, hb at 30 -> 60, then no heartbeat success
    const pts = [[0, 30], [10, 30], [10, 40], [20, 40], [20, 50], [30, 50], [30, 60], [70, 60]];
    d.lines(pts.map(([t, v]) => [X(t), 200 - (v - 30) * 4]), { stroke: C.sky, sw: 2.4 });
    [[10, 40], [20, 50], [30, 60]].forEach(([t, v]) => { d.dot(X(t), 200 - (v - 30) * 4, { fill: C.sky }); d.text(X(t), 252, 'heartbeat', { cls: 'xs', color: C.sky }); });
    d.text(X(0), 210, 't0', { cls: 'xs', a: 'start' });
    d.text(X(10) + 8, 152, 'deadline = t_send + 30 s', { cls: 'sm', a: 'start', color: C.sky });
    d.text(X(40), 100, 'heartbeats stop succeeding\n(partition or stall)', { cls: 'sm', color: C.acc });
    d.line(X(60), 60, X(60), 220, { stroke: C.acc, sw: 2, dash: [5, 4] });
    d.dot(X(60), 200 - 30 * 4 + 120 - 0, { fill: C.acc });
    d.text(X(60), 44, 'local deadline passes:\ncontext cancelled, never settle', { cls: 'sm', color: C.acc });
    d.arrow(X(60) + 4, 80, X(60) + 70, 80, { color: C.gray, head: 6 });
    d.text(X(72), 80, 'server expires\nlater', { cls: 'xs', a: 'start' });
    d.text(440, 282, 'deadline is always t_send + lease: the server started its own lease after t_send', { cls: 'xs' });
    return d;
  },

  shutdown() {
    const d = new D(880, 290, 'shutdown');
    const steps = [['SIGTERM', 'stop claiming', false], ['grace period', 'handlers finish\nnormally (20 s)', false], ['grace over', 'cancel survivors\ncause = errShutdown', true], ['Release', 'job back to ready\nattempt refunded', true], ['exit', 'after every settle\nresolved or timed out', false]];
    steps.forEach(([t, sub, acc], i) => {
      const x = 20 + i * 170;
      d.box(x, 60, 150, 50, t, { accent: acc, bold: true });
      d.text(x + 75, 134, sub, { cls: 'sm' });
      if (i < 4) d.arrow(x + 150, 85, x + 170, 85, { head: 6 });
    });
    d.cap(20, 20, 'what the worker does');
    d.box(20, 190, 400, 70, 'handler returns before grace ends', { ghost: true, sub: 'normal Complete or Fail, nothing special' });
    d.box(460, 190, 400, 70, 'worker killed instead (kill -9, OOM)', { fill: C.white, stroke: C.acc, sub: 'no Release: the reaper takes the job after one lease,\nand does not refund the attempt' });
    return d;
  },
};
