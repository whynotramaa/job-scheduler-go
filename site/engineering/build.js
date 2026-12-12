const fs = require('fs');
const path = require('path');
const { marked } = require('marked');
const { esc } = require('./lib/draw');

const root = __dirname;
const out = path.join(root, '../../docs/engineering/index.html');

const figs = {};
for (const f of fs.readdirSync(path.join(root, 'figs')).sort()) Object.assign(figs, require(path.join(root, 'figs', f)));

marked.setOptions({ gfm: true, breaks: false });

const toc = [];
let figN = 0;
let part = null;
const missing = [];

function figure(id, caption, mode) {
  const fn = figs[id];
  if (!fn) { missing.push(id); return `<p class="missing">missing figure ${esc(id)}</p>`; }
  figN += 1;
  const svg = fn().svg(caption);
  return `<figure class="fig ${mode || ''}" id="fig-${id}"><div class="fig-card">${svg}</div><figcaption><span class="fig-n">Figure ${figN}</span>${marked.parseInline(caption)}</figcaption></figure>`;
}

const BOX = { story: 'Picture this', note: null, warn: 'Watch out', interview: 'Interview lens', key: 'In one breath', numbers: 'Measured' };

function render(src) {
  const lines = src.split('\n');
  const html = [];
  let buf = [];
  const flush = () => { if (buf.length) { html.push(marked.parse(buf.join('\n'))); buf = []; } };
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i];
    let m;
    if ((m = l.match(/^@part (\S+) \| (.+?) \| (.+?)(?: \| (\S+))?$/))) {
      flush();
      if (part) html.push('</section>');
      const id = `part-${m[1].toLowerCase()}`;
      part = { id, num: m[1], title: m[2], sections: [] };
      toc.push(part);
      html.push(`<section class="part" id="${id}"><header class="part-open"><div class="part-num">${m[1]}</div><div><div class="kicker">Part ${m[1]}</div><h1>${esc(m[2])}</h1><p class="blurb">${marked.parseInline(m[3])}</p></div></header>`);
      if (m[4]) html.push(figure(m[4], `Where Part ${m[1]} sits in the system.`, 'where'));
    } else if ((m = l.match(/^@back (\S+) \| (.+?) \| (.+)$/))) {
      flush();
      if (part) html.push('</section>');
      part = { id: m[1], num: '', title: m[2], sections: [], back: true };
      toc.push(part);
      html.push(`<section class="part back" id="${m[1]}"><header class="part-open"><div><div class="kicker">Back matter</div><h1>${esc(m[2])}</h1><p class="blurb">${marked.parseInline(m[3])}</p></div></header>`);
    } else if ((m = l.match(/^## (\d+)\. (.+)$/))) {
      flush();
      const id = `s${m[1]}`;
      part.sections.push({ id, n: m[1], title: m[2] });
      html.push(`<h2 id="${id}"><span class="sec-n">${m[1]}</span>${marked.parseInline(m[2])}</h2>`);
    } else if ((m = l.match(/^@fig (\S+) \| (.+?)(?: \| (\S+))?$/))) {
      flush();
      html.push(figure(m[1], m[2], m[3]));
    } else if ((m = l.match(/^:::(\w+)\s*(.*)$/))) {
      flush();
      const kind = m[1];
      const title = m[2] || BOX[kind] || '';
      const body = [];
      i++;
      while (i < lines.length && lines[i].trim() !== ':::') body.push(lines[i++]);
      html.push(`<aside class="box ${kind}"><div class="box-t">${esc(title)}</div>${marked.parse(body.join('\n'))}</aside>`);
    } else {
      buf.push(l);
    }
  }
  flush();
  return html.join('\n');
}

let body = '';
for (const f of fs.readdirSync(path.join(root, 'chapters')).sort()) {
  body += render(fs.readFileSync(path.join(root, 'chapters', f), 'utf8'));
}
if (part) body += '</section>';

const tocHtml = toc.map((p) => `<li class="toc-part${p.back ? ' back' : ''}"><a href="#${p.id}">${p.num ? `<span>${p.num}</span>` : ''}${esc(p.title)}</a>${p.sections.length ? `<ol>${p.sections.map((s) => `<li><a href="#${s.id}"><span>${s.n}</span>${marked.parseInline(s.title)}</a></li>`).join('')}</ol>` : ''}</li>`).join('');

const front = fs.readFileSync(path.join(root, 'front.html'), 'utf8').replace('{{COVER}}', figs.cover ? figs.cover().svg('jobsched cover drawing') : '');
const css = fs.readFileSync(path.join(root, 'site.css'), 'utf8');
const js = fs.readFileSync(path.join(root, 'site.js'), 'utf8');

const words = body.replace(/<svg[\s\S]*?<\/svg>/g, '').replace(/<[^>]+>/g, ' ').split(/\s+/).filter(Boolean).length;

const html = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>jobsched engineering: how a fenced Postgres job scheduler is built</title>
<meta name="description" content="The complete engineering documentation of jobsched, a fault-tolerant distributed job scheduler in Go and PostgreSQL: use case, data model, protocols, worker library, testing, benchmarks, decisions and caveats.">
<link rel="preload" href="fonts/season.woff2" as="font" type="font/woff2" crossorigin>
<link rel="preload" href="fonts/matter.woff2" as="font" type="font/woff2" crossorigin>
<style>${css}</style>
</head>
<body>
<div id="progress"></div>
<button id="menu" aria-label="Contents">Contents</button>
<nav id="toc" aria-label="Contents"><a class="toc-home" href="#top">jobsched <em>engineering</em></a><ol>${tocHtml}</ol></nav>
<main id="top">
${front}
${body}
<footer class="colophon"><p>Set in Season and Matter. Every figure is drawn in code at build time. Every number comes from a test or benchmark run recorded in <code>docs/benchmarks.md</code>, <code>docs/findings.md</code> or <code>docs/decisions.md</code>.</p></footer>
</main>
<script>${js}</script>
</body>
</html>
`;

fs.writeFileSync(out, html);
console.log(`wrote ${path.relative(process.cwd(), out)}: ${toc.length} parts, ${toc.reduce((a, p) => a + p.sections.length, 0)} sections, ${figN} figures, ~${words} words, ${(html.length / 1024).toFixed(0)} KiB`);
if (missing.length) { console.error('missing figures:', missing.join(', ')); process.exitCode = 1; }
