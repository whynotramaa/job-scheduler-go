const { D, C } = require('../lib/draw');

module.exports = {
  composemap() {
    const d = new D(880, 400, 'composemap');
    d.rect(10, 10, 860, 380, { fill: 'none', stroke: C.line, dash: [5, 4], r: 14 });
    d.text(70, 28, 'docker compose, one host', { cls: 'cap', a: 'start' });
    d.box(30, 60, 190, 62, 'worker-1', { bold: true, sub: '16 slots, stop grace 30 s' });
    d.box(30, 160, 190, 62, 'worker-2', { bold: true, sub: '16 slots, stop grace 30 s' });
    d.box(330, 60, 210, 62, 'schedulerd-1', { bold: true, accent: true, sub: 'gRPC 7070, metrics 9090' });
    d.box(330, 160, 210, 62, 'schedulerd-2', { bold: true, accent: true, sub: 'gRPC 7071, metrics 9092' });
    d.box(650, 90, 190, 100, 'PostgreSQL 18', { sky: true, bold: true, sub: 'volume pgdata\nmax_connections 200' });
    [[91, 91], [91, 191], [191, 91], [191, 191]].forEach(([a, b], i) => d.arrow(220, a, 330, b, { color: C.ink2, head: 6 }));
    d.text(275, 44, 'workers dial both schedulerd addresses', { cls: 'xs' });
    d.arrow(540, 91, 650, 120, { color: C.ink2, head: 6, both: true });
    d.arrow(540, 191, 650, 160, { color: C.ink2, head: 6, both: true });
    d.box(330, 300, 210, 56, 'Prometheus', { bold: true, sub: 'scrapes every 5 s, keeps 7 d' });
    d.box(650, 300, 190, 56, 'Grafana', { bold: true, sub: 'anonymous viewer, port 3000' });
    d.arrow(540, 328, 650, 328, { color: C.ink2, head: 6 });
    d.arrow(435, 300, 435, 222, { color: C.acc, dash: [4, 3], head: 6 });
    d.carrow(330, 330, 125, 222, -50, { color: C.acc, dash: [4, 3], head: 6 });
    d.text(160, 290, 'scrapes workers :9091', { cls: 'xs', color: C.acc });
    d.text(470, 262, 'scrapes :9090', { cls: 'xs', color: C.acc, a: 'start' });
    d.text(745, 224, 'every published port is\nbound to 127.0.0.1', { cls: 'xs', vc: true });
    return d;
  },

  cipipeline() {
    const d = new D(880, 340, 'cipipeline');
    d.box(20, 110, 150, 60, 'push or\npull request', { bold: true });
    const jobs = [['lint', 'buf lint and breaking, generated code is current,\ngolangci-lint, go vet (plain and bench tag)'], ['test', 'go test -race, e2e against PostgreSQL'], ['chaos-smoke', 'seeds 1 2 3 plus the stored regression schedule'], ['docker', 'build the image, do not push']];
    jobs.forEach(([t, sub], i) => {
      const y = 14 + i * 58;
      d.box(300, y, 560, 48, t, { accent: t === 'chaos-smoke', bold: true, sub });
      d.arrow(170, 140, 300, y + 24, { color: C.ink2, head: 6 });
    });
    d.cap(20, 262, 'on a schedule, 03:17 UTC, or by hand');
    d.box(20, 274, 840, 52, 'nightly chaos sweep: 30 random seeds, 45 s each, 5 replays of any failure', { ghost: true, bold: true, sub: 'on failure it uploads schedule, minimal schedule, report and logs' });
    return d;
  },
};
