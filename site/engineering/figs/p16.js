const { D, C } = require('../lib/draw');

module.exports = {
  cardgrid() {
    const d = new D(880, 440, 'cardgrid');
    const cards = [
      ['Lease', 'a time-limited right to run a job; expires if not renewed'],
      ['Fence', 'a number that grows on every claim; stale holders are refused'],
      ['attempts table', 'one immutable row per claim; makes replays detectable'],
      ['Reaper', 'takes back jobs whose lease ran out'],
      ['Materializer', 'turns a due schedule slot into exactly one job'],
      ['Retention', 'deletes finished jobs in small batches'],
      ['Wakeup hub', 'wakes long-polling workers without a busy loop'],
      ['Store', 'the only package that writes SQL'],
      ['Worker library', 'slots, local deadlines, batched heartbeats'],
      ['Invariants', 'ten statements that must always hold'],
      ['Chaos harness', 'kills and delays real processes, then checks them'],
      ['Dashboard', 'fourteen panels, provisioned from files'],
    ];
    cards.forEach(([t, s], i) => {
      const col = i % 3, row = Math.floor(i / 3);
      const x = 14 + col * 290, y = 14 + row * 106;
      d.rect(x, y, 276, 92, { fill: i % 2 === 0 ? C.card : C.white, stroke: C.ink2, r: 10 });
      d.text(x + 16, y + 26, t, { cls: 'ttl', a: 'start' });
      d.text(x + 16, y + 56, s.length > 36 ? s.replace(/(.{20,36}) /, '$1\n') : s, { cls: 'sm', a: 'start', vc: true });
    });
    return d;
  },
};
