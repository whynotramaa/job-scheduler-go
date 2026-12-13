const { D, C } = require('../lib/draw');

module.exports = {
  invmap() {
    const d = new D(880, 440, 'invmap');
    const rows = [
      ['I1', 'every job ends terminal', ['q']],
      ['I2', 'one success per job, fence matches', ['i', 'q']],
      ['I3', 'one job per schedule slot', ['i', 'q']],
      ['I4', 'attempts in bounds, legal moves only', ['c', 'q']],
      ['I5', 'fence moves only on claim, by +1', ['c']],
      ['I6', 'running means lease columns set', ['c', 'q']],
      ['I7', 'running means one open attempt', ['q']],
      ['I8', 'attempt fences are exactly 1..n', ['q']],
      ['I9', 'no wrong STALE_FENCE reply', ['q', 'l']],
      ['I10', 'violation counter is zero', ['m']],
    ];
    const cols = [['c', 'CHECK or\ntrigger'], ['i', 'unique\nindex'], ['q', 'SQL query'], ['l', 'worker\nsettle log'], ['m', 'metric']];
    const cx = (k) => 400 + cols.findIndex((c) => c[0] === k) * 100;
    cols.forEach(([k, t]) => d.text(cx(k), 30, t, { cls: 'sm', vc: true }));
    d.line(20, 56, 860, 56, { stroke: C.ink2, sw: 1.1 });
    rows.forEach(([id, t, on], i) => {
      const y = 78 + i * 35;
      if (i % 2 === 0) d.fillRect(14, y - 16, 852, 32, C.accFaint, { stroke: 'none', rough: 0 });
      d.text(36, y, id, { cls: 'mono', a: 'start' });
      d.text(86, y, t, { cls: 'lbl', a: 'start' });
      for (const k of on) d.dot(cx(k), y, { r: 6, fill: k === 'q' ? C.sky : C.acc });
    });
    d.text(30, 428, 'orange: enforced as the write happens, the database refuses. blue: checked after the fact by a query.', { cls: 'xs', a: 'start' });
    return d;
  },

  chaosrig() {
    const d = new D(880, 380, 'chaosrig');
    d.rect(30, 70, 230, 130, { fill: C.card, stroke: C.ink, r: 12 });
    d.text(145, 94, 'cmd/chaos', { cls: 'ttl' });
    d.text(145, 140, 'schedule = pure function of a seed\nplays faults at fixed times\nthen judges the result', { cls: 'xs', vc: true });
    d.rect(420, 14, 440, 262, { fill: 'none', stroke: C.line, dash: [5, 4], r: 14 });
    d.text(640, 32, 'real processes, not mocks', { cls: 'cap' });
    d.box(440, 46, 400, 52, 'PostgreSQL (docker container)', { sky: true, bold: true });
    d.box(440, 130, 400, 52, 'schedulerd, two processes', { bold: true });
    d.box(440, 214, 400, 52, 'workers, three processes', { bold: true, sub: 'each writes a settle log' });
    d.arrow(640, 182, 640, 214, { both: true, color: C.ink2, head: 6 });
    d.arrow(640, 98, 640, 130, { both: true, color: C.ink2, head: 6 });
    d.text(654, 198, 'gRPC with drop and delay rules', { cls: 'xs', a: 'start' });
    d.text(654, 114, 'SQL', { cls: 'xs', a: 'start' });
    d.arrow(260, 110, 440, 72, { color: C.acc, head: 7 });
    d.arrow(260, 135, 440, 156, { color: C.acc, head: 7 });
    d.arrow(260, 165, 440, 240, { color: C.acc, head: 7 });
    d.text(290, 58, 'docker restart, pause', { cls: 'xs', a: 'start', color: C.acc });
    d.text(300, 124, 'kill -9', { cls: 'xs', a: 'start', color: C.acc });
    d.text(270, 236, 'kill -9, SIGSTOP', { cls: 'xs', a: 'start', color: C.acc });
    d.box(30, 304, 830, 58, 'after the faults stop: wait up to 60 s for every job to be terminal, then check I1 to I10', { accent: true, bold: true });
    d.arrow(145, 200, 145, 304, { color: C.acc, head: 7 });
    return d;
  },

  faultline() {
    const d = new D(880, 330, 'faultline');
    const X = (t) => 120 + t * 38;
    const END = 17;
    const lanes = [['rules', 52], ['worker 0', 100], ['worker 1', 148], ['schedulerd', 196], ['PostgreSQL', 244]];
    lanes.forEach(([n, y]) => { d.text(100, y, n, { cls: 'sm', a: 'end' }); d.line(120, y, X(END), y, { stroke: C.faint, sw: 1 }); });
    d.rect(X(END) + 6, 30, 104, 236, { fill: C.oliveSoft, stroke: C.olive, dash: [4, 3], r: 8, sw: 1 });
    d.text(X(END) + 58, 50, 'settle period', { cls: 'sm', color: C.olive });
    d.text(X(END) + 58, 120, 'faults over:\nwait for every\njob to finish,\nthen check\nI1 to I10', { cls: 'xs', vc: true });
    d.lines([[120, 52], [X(END), 52]], { stroke: C.sky, sw: 2.6 });
    d.text(X(7.5), 38, 'whole run: drop 4.7% of requests, drop 9.8% of responses, delay 3.7%', { cls: 'xs', color: C.sky });
    const hit = (t, y, label, o = {}) => { d.dot(X(t), y, { r: 6, fill: C.acc }); d.text(X(t) + 10, y - 14, label, { cls: 'xs', a: 'start', color: C.acc, ...o }); };
    const bar = (t, len, y, label) => { d.fillRect(X(t), y - 8, len * 38, 16, C.accSoft, { stroke: C.acc }); d.text(X(t) + 6, y - 18, label, { cls: 'xs', a: 'start', color: C.acc }); };
    hit(0.16, 148, 'kill -9  0.16 s');
    hit(8.69, 196, 'kill -9  8.69 s');
    hit(5.21, 244, 'restart  5.21 s');
    bar(11.28, 5.61, 100, 'SIGSTOP freeze  11.28 s, 5.6 s long');
    bar(11.3, 2.96, 244, 'pause  11.3 s, 3.0 s');
    d.line(120, 280, X(END), 280, { stroke: C.ink2 });
    for (let t = 0; t <= 15; t += 5) { d.line(X(t), 276, X(t), 284, { stroke: C.ink2, sw: 1 }); d.text(X(t), 298, `${t} s`, { cls: 'xs' }); }
    d.cap(20, 14, 'seed 2: 150 jobs of 885 ms, 3 workers, lease 2 s');
    return d;
  },

  ddmin() {
    const d = new D(880, 340, 'ddmin');
    const lab = ['e1', 'e2', 'e3', 'e4', 'e5', 'e6', 'e7', 'e8'];
    const rows = [
      ['start', [], 'fails', true],
      ['drop e1 to e4', [0, 1, 2, 3], 'still fails: keep the cut', true],
      ['drop e5, e6', [0, 1, 2, 3, 4, 5], 'passes: put them back', false],
      ['drop e7, e8', [0, 1, 2, 3, 6, 7], 'still fails: keep the cut', true],
      ['drop e5', [0, 1, 2, 3, 4, 6, 7], 'still fails: keep the cut', true],
    ];
    d.cap(20, 16, 'illustration: eight faults, the culprit is e6');
    rows.forEach(([t, off, v, fails], r) => {
      const y = 38 + r * 56;
      d.text(20, y + 16, t, { cls: 'lbl', a: 'start' });
      d.chips(220, y, lab.map((l, i) => (off.includes(i) ? { t: l, ghost: true, dash: [3, 3] } : { t: l, acc: i === 5 })), { w: 54, h: 32, gap: 8, cls: 'mono' });
      d.text(720, y + 16, v, { cls: 'sm', a: 'start', color: fails ? C.acc : C.olive });
    });
    d.text(440, 320, 'then halve the job count and the job duration while it still fails. Each try is replayed 3 times; one failure counts.', { cls: 'xs' });
    return d;
  },
};
