const { D, C } = require('../lib/draw');

// the whole system, small; `on` lists the components lit for a part
function where(on, id) {
  const d = new D(760, 352, id);
  const lit = (k) => on.includes(k) || on.includes('all');
  const st = (k) => (lit(k) ? { accent: true } : { ghost: true });
  // schedulerd frame
  d.rect(170, 18, 312, 180, { fill: lit('sched') ? C.accFaint : 'none', stroke: lit('sched') ? C.acc : C.line, dash: [5, 4], r: 14 });
  d.text(326, 36, 'schedulerd  (x N, stateless)', { cls: 'sm', color: lit('sched') ? C.ink : C.gray });
  d.box(186, 52, 280, 38, 'gRPC API', st('api'));
  d.box(186, 100, 96, 38, 'wakeup hub', st('hub'));
  d.box(292, 100, 174, 38, 'reaper · materializer\nretention · gauges', { ...st('loops'), cls: 'sm' });
  d.box(186, 148, 280, 36, 'store  (all SQL)', st('store'));
  // postgres
  d.rect(170, 232, 312, 92, { fill: lit('pg') ? C.accFaint : 'none', stroke: lit('pg') ? C.acc : C.line, dash: [5, 4], r: 14 });
  d.text(326, 250, 'PostgreSQL 18  (single node, source of truth)', { cls: 'sm', color: lit('pg') ? C.ink : C.gray });
  d.box(186, 266, 84, 42, 'jobs', st('jobs'));
  d.box(282, 266, 84, 42, 'attempts', st('attempts'));
  d.box(378, 266, 88, 42, 'schedules', st('schedules'));
  // client
  d.box(22, 52, 116, 52, 'jobctl / app', { ...st('client'), sub: 'SchedulerService' });
  d.arrow(138, 71, 186, 71, { color: lit('client') ? C.acc : C.line });
  // workers
  d.rect(530, 30, 206, 168, { fill: lit('worker') ? C.accFaint : 'none', stroke: lit('worker') ? C.acc : C.line, dash: [5, 4], r: 14 });
  d.text(633, 48, 'workers  (x K)', { cls: 'sm', color: lit('worker') ? C.ink : C.gray });
  d.box(546, 62, 174, 40, 'pkg/worker', { ...st('lib'), sub: 'slots · heartbeats · leases' });
  d.box(546, 112, 82, 34, 'handler', st('handler'));
  d.box(638, 112, 82, 34, 'handler', st('handler'));
  d.box(546, 154, 174, 30, 'slot semaphore  S', st('lib'));
  d.arrow(530, 71, 466, 71, { color: lit('worker') || lit('api') ? C.acc : C.line, both: true });
  d.text(498, 92, 'Claim\nHeartbeat\nSettle', { cls: 'xs', a: 'middle' });
  d.arrow(326, 184, 326, 232, { color: lit('store') || lit('pg') ? C.acc : C.line, both: true });
  // observability
  d.box(530, 232, 98, 42, 'Prometheus', st('obs'));
  d.box(638, 232, 98, 42, 'Grafana', st('obs'));
  d.arrow(628, 253, 638, 253, { color: lit('obs') ? C.acc : C.line, head: 6 });
  d.arrow(633, 198, 600, 232, { color: lit('obs') ? C.acc : C.line, dash: [3, 3], head: 6 });
  d.carrow(482, 150, 530, 246, 18, { color: lit('obs') ? C.acc : C.line, dash: [3, 3], head: 6 });
  // tests
  d.box(530, 288, 206, 36, 'e2e · chaos · bench', { ...st('tests'), sub: null });
  d.box(22, 266, 116, 42, 'compose · CI', st('ship'));
  return d;
}

const MAP = {
  where1: ['client', 'worker', 'pg'],
  where2: ['all'],
  where3: ['pg', 'jobs', 'attempts', 'schedules'],
  where4: ['pg', 'lib', 'store'],
  where5: ['client', 'api', 'store', 'jobs', 'attempts'],
  where6: ['lib', 'api', 'loops', 'jobs', 'attempts'],
  where7: ['worker', 'api', 'store', 'jobs', 'attempts'],
  where8: ['hub', 'api', 'lib'],
  where9: ['loops', 'schedules', 'jobs'],
  where10: ['worker', 'lib', 'handler'],
  where11: ['sched', 'api', 'hub', 'loops', 'store'],
  where12: ['obs'],
  where13: ['tests'],
  where14: ['tests', 'pg'],
  where15: ['ship', 'obs'],
  where16: ['all'],
};
const out = {};
for (const [k, v] of Object.entries(MAP)) out[k] = () => where(v, k);

// cover: the story of job 42 in one drawing
out.cover = () => {
  const d = new D(560, 600, 'cover');
  d.cap(20, 24, 'job 42, two workers, one truth');
  // timeline axis
  d.line(60, 70, 60, 560, { stroke: C.line, sw: 1 });
  const ev = [
    [92, 'A claims  fence 1', C.ink],
    [170, 'A freezes (SIGSTOP)', C.gray],
    [248, 'lease ends, reaper expires (42, 1)', C.ink],
    [326, 'B claims  fence 2', C.ink],
    [404, 'B completes (42, 2)', C.acc],
    [482, 'A wakes, sends Complete (42, 1)', C.gray],
  ];
  ev.forEach(([y, t, col]) => { d.dot(60, y, { fill: col }); d.text(78, y, t, { a: 'start', cls: 'lbl', color: col === C.gray ? C.ink2 : C.ink }); });
  // attempts ledger
  d.rect(330, 300, 210, 150, { fill: C.white, stroke: C.ink, r: 10 });
  d.text(435, 318, 'attempts', { cls: 'ttl' });
  d.line(330, 334, 540, 334, { stroke: C.ink2, sw: 1 });
  d.text(350, 350, 'job', { cls: 'xs', a: 'start' }); d.text(396, 350, 'fence', { cls: 'xs', a: 'start' }); d.text(452, 350, 'outcome', { cls: 'xs', a: 'start' });
  d.mono(350, 378, '42', { a: 'start' }); d.mono(410, 378, '1', { a: 'start' }); d.mono(452, 378, 'expired', { a: 'start' });
  d.fillRect(334, 394, 202, 30, C.accSoft, { r: 6 });
  d.mono(350, 409, '42', { a: 'start' }); d.mono(410, 409, '2', { a: 'start' }); d.mono(452, 409, 'succeeded', { a: 'start', color: C.acc });
  d.text(435, 436, 'immutable once written', { cls: 'xs' });
  // stale bounce
  d.box(330, 500, 210, 46, 'STALE_FENCE', { fill: C.white, stroke: C.acc, cls: 'mono' });
  d.carrow(300, 482, 330, 520, -26, { color: C.acc });
  d.hand(420, 572, 'the old worker loses, politely', { a: 'middle' });
  // two workers
  d.box(330, 60, 96, 52, 'worker A', { ghost: true, sub: 'frozen' });
  d.box(444, 60, 96, 52, 'worker B', { accent: true, sub: 'alive' });
  d.rect(330, 150, 210, 96, { fill: C.card, stroke: C.ink, r: 10 });
  d.text(435, 170, 'jobs row 42', { cls: 'ttl' });
  d.mono(350, 198, 'state  succeeded', { a: 'start' });
  d.mono(350, 220, 'fence  2', { a: 'start' });
  d.arrow(492, 112, 470, 150, { color: C.acc });
  d.arrow(378, 112, 400, 150, { color: C.line, dash: [4, 4] });
  d.arrow(435, 246, 435, 300, { color: C.ink2 });
  return d;
};

module.exports = out;
