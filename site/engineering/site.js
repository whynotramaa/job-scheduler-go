(() => {
  const bar = document.getElementById('progress');
  const links = [...document.querySelectorAll('#toc a[href^="#s"], #toc .toc-part > a')];
  const targets = links.map((a) => document.getElementById(a.getAttribute('href').slice(1))).filter(Boolean);
  let ticking = false;
  const onScroll = () => {
    ticking = false;
    const h = document.documentElement;
    bar.style.width = `${(h.scrollTop / (h.scrollHeight - h.clientHeight)) * 100}%`;
    let cur = null;
    for (const t of targets) { if (t.getBoundingClientRect().top < 140) cur = t; else break; }
    for (const a of links) a.classList.toggle('active', cur && a.getAttribute('href') === `#${cur.id}`);
    document.querySelectorAll('#toc .toc-part').forEach((p) => p.classList.toggle('open', !!(cur && p.querySelector(`a[href="#${cur.id}"]`))));
  };
  window.addEventListener('scroll', () => { if (!ticking) { ticking = true; requestAnimationFrame(onScroll); } }, { passive: true });
  onScroll();
  const menu = document.getElementById('menu');
  menu.addEventListener('click', () => document.body.classList.toggle('toc-open'));
  document.getElementById('toc').addEventListener('click', (e) => { if (e.target.closest('a')) document.body.classList.remove('toc-open'); });
})();
