const fs = require('fs'); const path = require('path');
const { chromium } = require('playwright');
const figs = {};
for (const f of fs.readdirSync(path.join(__dirname, 'figs')).sort()) { delete require.cache[require.resolve('./figs/' + f)]; Object.assign(figs, require('./figs/' + f)); }
const ids = process.argv.slice(2);
const css = fs.readFileSync(path.join(__dirname, 'site.css'), 'utf8').replace(/url\('fonts\//g, "url('file://" + path.join(__dirname, '../../docs/engineering/fonts/'));
const body = ids.map((id) => `<div style="margin:14px;width:900px"><div style="font:12px monospace">${id}</div><div class="fig-card">${figs[id]().svg(id)}</div></div>`).join('');
const file = path.join(__dirname, 'out', 'preview.html');
fs.mkdirSync(path.dirname(file), { recursive: true });
fs.writeFileSync(file, `<html><head><style>${css} body{display:block}</style></head><body>${body}</body></html>`);
(async () => {
  const b = await chromium.launch(); const p = await b.newPage({ viewport: { width: 930, height: 600 } });
  await p.goto('file://' + file); await p.waitForTimeout(400);
  await p.screenshot({ path: path.join(__dirname, 'out', 'preview.png'), fullPage: true }); await b.close();
})();
