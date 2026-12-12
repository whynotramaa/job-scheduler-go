const { D, C } = require('../lib/draw');

module.exports = {
  ghosts() {
    const d = new D(880, 320, 'ghosts');
    const panels = [
      ['1  Crash', 'kill -9, OOM, reboot', 'dead for good: silence is the truth'],
      ['2  Freeze', 'SIGSTOP, GC pause, VM migration', 'looks dead, wakes up and reports'],
      ['3  Partition', 'network gone, process fine', 'keeps working, cannot be told to stop'],
      ['4  Lost response', 'request landed, reply did not', 'retries something already applied'],
    ];
    panels.forEach(([t, sub, note], i) => {
      const x = 14 + i * 218;
      d.rect(x, 14, 204, 272, { fill: i === 1 || i === 3 ? C.accFaint : C.card, stroke: i === 1 || i === 3 ? C.acc : C.ink2, r: 12 });
      d.text(x + 102, 38, t, { cls: 'ttl' });
      d.text(x + 102, 58, sub, { cls: 'xs' });
      d.box(x + 18, 88, 66, 40, 'worker', { fill: C.white });
      d.box(x + 120, 88, 66, 40, 'server', { fill: C.white });
      if (i === 0) {
        d.line(x + 22, 92, x + 80, 124, { stroke: C.acc, sw: 2 }); d.line(x + 80, 92, x + 22, 124, { stroke: C.acc, sw: 2 });
        d.arrow(x + 120, 160, x + 84, 160, { color: C.line, dash: [4, 4] });
        d.text(x + 102, 178, 'nothing ever again', { cls: 'xs' });
      }
      if (i === 1) {
        d.text(x + 51, 145, '|| paused 40 s', { cls: 'mono', color: C.acc });
        d.arrow(x + 120, 170, x + 84, 170, { color: C.ink2 });
        d.text(x + 102, 186, 'job given to someone else', { cls: 'xs' });
        d.arrow(x + 84, 210, x + 120, 210, { color: C.acc });
        d.text(x + 102, 226, 'Complete(42, 1) after waking', { cls: 'xs', color: C.acc });
      }
      if (i === 2) {
        d.line(x + 102, 80, x + 102, 230, { stroke: C.acc, sw: 2, dash: [6, 5] });
        d.text(x + 51, 150, 'still\nworking', { cls: 'xs' });
        d.text(x + 153, 150, 'sees\nsilence', { cls: 'xs' });
      }
      if (i === 3) {
        d.arrow(x + 84, 150, x + 120, 150, { color: C.ink2 });
        d.text(x + 102, 138, 'Fail(42, 1)', { cls: 'mono' });
        d.text(x + 153, 168, 'applied', { cls: 'xs', color: C.olive });
        d.line(x + 120, 192, x + 98, 192, { stroke: C.ink2 });
        d.line(x + 92, 186, x + 102, 198, { stroke: C.acc, sw: 2 }); d.line(x + 102, 186, x + 92, 198, { stroke: C.acc, sw: 2 });
        d.text(x + 102, 214, 'reply lost, so it retries', { cls: 'xs', color: C.acc });
      }
      d.text(x + 102, 262, note, { cls: 'sm', color: i === 1 || i === 3 ? C.ink : C.ink2 });
    });
    d.hand(660, 306, 'the two that fool naive designs', {});
    return d;
  },

  sideeffect() {
    const d = new D(820, 250, 'sideeffect');
    d.cap(14, 20, 'worker a sends the email, then freezes');
    const xs = [60, 220, 380, 540, 700];
    const steps = ['A claims\nfence 1', 'A sends email\n(effect leaves)', 'A freezes,\nlease expires', 'B claims fence 2,\nsends again', 'B completes;\nA gets STALE'];
    d.line(40, 110, 780, 110, { stroke: C.line });
    steps.forEach((s, i) => {
      const acc = i === 1 || i === 3;
      d.circle(xs[i], 110, 16, { fill: acc ? C.acc : C.white, stroke: acc ? C.acc : C.ink });
      d.text(xs[i], 150, s, { cls: 'lbl' });
      d.text(xs[i], 80, String(i + 1), { cls: 'num', color: acc ? C.acc : C.ink2 });
    });
    d.box(150, 196, 140, 38, 'inbox: receipt #1', { fill: C.white, stroke: C.acc, cls: 'sm' });
    d.box(470, 196, 140, 38, 'inbox: receipt #2', { fill: C.white, stroke: C.acc, cls: 'sm' });
    d.arrow(220, 176, 220, 196, { color: C.acc, head: 6 });
    d.arrow(540, 176, 540, 196, { color: C.acc, head: 6 });
    d.hand(700, 216, 'fix: provider dedupes\non key = job ID', { a: 'middle' });
    return d;
  },

  system() {
    const d = new D(900, 420, 'system');
    d.box(20, 40, 150, 56, 'Larkspur web app', { sub: 'SubmitJob' });
    d.box(20, 116, 150, 56, 'jobctl', { sub: 'operator CLI' });
    [0, 1].forEach((i) => {
      const y = 30 + i * 150;
      d.rect(250, y, 260, 128, { fill: C.card, stroke: C.ink, r: 12 });
      d.text(380, y + 20, `schedulerd-${i + 1}`, { cls: 'ttl' });
      d.box(264, y + 36, 112, 34, 'SchedulerService', { fill: C.white, cls: 'sm' });
      d.box(384, y + 36, 112, 34, 'WorkerService', { fill: C.accSoft, stroke: C.acc, cls: 'sm' });
      d.text(380, y + 92, 'reaper · materializer · retention', { cls: 'xs' });
      d.text(380, y + 108, 'gauges · hub ticker · wakeup hub', { cls: 'xs' });
    });
    d.arrow(170, 68, 264, 82, { color: C.ink2 });
    d.arrow(170, 144, 264, 232, { color: C.ink2 });
    // pg
    d.rect(250, 330, 260, 74, { fill: C.white, stroke: C.ink, r: 12 });
    d.text(380, 346, 'PostgreSQL 18', { cls: 'ttl' });
    d.chips(266, 362, ['jobs', 'attempts', 'schedules'], { w: 74, h: 28, cls: 'sm' });
    d.elbow([[250, 110], [228, 110], [228, 360], [250, 360]], { color: C.ink2 });
    d.arrow(300, 308, 300, 330, { color: C.ink2, both: true });
    d.hand(605, 172, 'no arrow between\nthe two schedulers', { a: 'middle' });
    // workers
    [0, 1].forEach((i) => {
      const y = 40 + i * 160;
      d.rect(700, y, 180, 130, { fill: C.card, stroke: C.ink, r: 12 });
      d.text(790, y + 20, `worker-${i + 1}  (16 slots)`, { cls: 'ttl' });
      d.chips(714, y + 38, Array.from({ length: 8 }, (_, k) => ({ t: '', acc: k < 5 + i * 2, fill: k < 5 + i * 2 ? C.accSoft : C.white })), { w: 14, h: 18, gap: 5 });
      d.chips(714, y + 62, Array.from({ length: 8 }, (_, k) => ({ t: '', acc: k < 3, fill: k < 3 ? C.accSoft : C.white })), { w: 14, h: 18, gap: 5 });
      d.text(790, y + 100, 'handlers: send_receipt,\nbuild_report', { cls: 'xs' });
    });
    d.arrow(700, 100, 496, 86, { color: C.acc, both: true });
    d.arrow(700, 260, 496, 236, { color: C.acc, both: true });
    d.text(610, 70, 'Claim · Heartbeat · Settle', { cls: 'xs' });
    d.text(780, 380, 'any worker may talk to\nany schedulerd (round robin)', { cls: 'xs' });
    return d;
  },

  life() {
    const d = new D(900, 330, 'life');
    const st = [
      [20, 'SubmitJob', 'row: ready\nfence 0, attempt 0', false],
      [200, 'Claim', 'running, fence 1\nattempt (42,1) open', true],
      [380, 'Heartbeat ×n', 'lease_until\n+30 s every 10 s', false],
      [560, 'Complete(42, 1)', 'succeeded\n(42,1) succeeded', true],
      [740, 'Retention', 'row deleted after 7 d\nattempts cascade', false],
    ];
    st.forEach(([x, t, sub, acc], i) => {
      d.box(x, 40, 140, 46, t, { accent: acc, cls: 'lbl', bold: true });
      d.text(x + 70, 112, sub, { cls: 'sm' });
      if (i < st.length - 1) d.arrow(x + 140, 63, x + 180, 63);
    });
    d.cap(20, 20, 'happy path');
    d.cap(20, 176, 'if the worker dies');
    d.box(380, 200, 140, 46, 'lease runs out', { ghost: true });
    d.box(560, 200, 160, 46, 'Reaper', { accent: true, bold: true });
    d.text(640, 268, 'ready again, run_at = now\n(42,1) expired', { cls: 'sm' });
    d.arrow(520, 223, 560, 223);
    d.carrow(450, 136, 450, 200, 0, { color: C.line, dash: [4, 4] });
    d.elbow([[720, 223], [800, 223], [800, 296], [270, 296], [270, 136]], { color: C.acc });
    d.text(530, 312, 'claimed again: fence 2, attempt (42,2)', { cls: 'xs', color: C.acc });
    return d;
  },

  pull() {
    const d = new D(820, 230, 'pull');
    d.rect(20, 30, 360, 170, { fill: C.card, stroke: C.ink, r: 12 });
    d.text(200, 52, 'worker-1: 16 slots, 13 busy', { cls: 'ttl' });
    d.chips(40, 74, Array.from({ length: 8 }, () => ({ t: '', acc: true })), { w: 34, h: 30, gap: 7 });
    d.chips(40, 112, Array.from({ length: 8 }, (_, k) => ({ t: k < 5 ? '' : 'free', acc: k < 5, ghost: k >= 5 })), { w: 34, h: 30, gap: 7, cls: 'xs' });
    d.text(200, 172, 'free = S − in_use = 3', { cls: 'mono' });
    d.arrow(380, 100, 520, 100, { color: C.acc });
    d.text(450, 86, 'Claim(max_jobs = 3)', { cls: 'mono' });
    d.arrow(520, 140, 380, 140, { color: C.ink2 });
    d.text(450, 156, '≤ 3 jobs', { cls: 'mono' });
    d.box(520, 70, 280, 100, 'schedulerd', { fill: C.white, sub: 'knows nothing about worker capacity' });
    d.hand(600, 210, 'all 16 busy? it does not ask', { a: 'middle' });
    return d;
  },
};
