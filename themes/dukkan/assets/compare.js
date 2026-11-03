/* Dukkan — compare up to three products by their spec tables. The picks live
   in this browser only (localStorage, guarded: private windows and blocked
   storage just mean nothing is remembered). */
(() => {
  const tray = document.querySelector('[data-compare-tray]');
  const dialog = document.querySelector('[data-compare-dialog]');
  if (!tray || !dialog) return;
  const KEY = 'dukkan.compare';
  const max = Number(tray.dataset.max) || 3;
  const load = () => { try { return JSON.parse(localStorage.getItem(KEY)) || []; } catch { return []; } };
  const save = (list) => { try { localStorage.setItem(KEY, JSON.stringify(list)); } catch { /* not remembered */ } };
  let picks = load().slice(0, max);
  const body = dialog.querySelector('[data-compare-body]');
  const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

  const render = () => {
    document.querySelectorAll('[data-compare-toggle]').forEach((b) => {
      const on = picks.some((p) => p.url === b.dataset.url);
      b.setAttribute('aria-pressed', String(on));
      b.disabled = !on && picks.length >= max;
      b.title = b.disabled ? tray.dataset.full : '';
    });
    tray.hidden = picks.length === 0;
    tray.querySelector('[data-compare-items]').innerHTML = picks.map((p) =>
      `<li>${p.image ? `<img src="${esc(p.image)}" alt="" width="48" height="48" loading="lazy">` : ''}<span>${esc(p.title)}</span></li>`).join('');
    tray.querySelector('[data-compare-hint]').hidden = picks.length >= 2;
    tray.querySelector('[data-compare-open]').disabled = picks.length < 2;
  };

  document.addEventListener('click', (e) => {
    const t = e.target.closest('[data-compare-toggle]');
    if (t) {
      const i = picks.findIndex((p) => p.url === t.dataset.url);
      if (i >= 0) picks.splice(i, 1);
      else if (picks.length < max) picks.push({ url: t.dataset.url, title: t.dataset.title, image: t.dataset.image });
      save(picks); render();
      return;
    }
    if (e.target.closest('[data-compare-clear]')) { picks = []; save(picks); render(); return; }
    if (e.target.closest('[data-compare-open]')) { open(); return; }
    if (e.target.closest('[data-compare-close]')) { dialog.close(); return; }
    const rm = e.target.closest('[data-compare-remove]');
    if (rm) {
      picks = picks.filter((p) => p.url !== rm.dataset.compareRemove); save(picks); render();
      if (picks.length < 2) dialog.close(); else open();
    }
  });

  // Each product's ?view=compare page: picture, title, price, stock, specs.
  async function open() {
    if (!dialog.open) dialog.showModal();
    body.innerHTML = `<p class="muted">${esc(body.dataset.loading)}</p>`;
    try {
      const items = await Promise.all(picks.map(async (p) => {
        const html = await (await fetch(`${p.url}?view=compare`)).text();
        const el = new DOMParser().parseFromString(html, 'text/html').querySelector('[data-compare-item]');
        const specs = new Map();
        el?.querySelectorAll('[data-compare-specs] > div').forEach((row) => specs.set(row.querySelector('dt').textContent.trim(), row.querySelector('dd').innerHTML));
        return { p, el, specs };
      }));
      // Every label any product has, in the order they first appear.
      const labels = [...new Set(items.flatMap((it) => [...it.specs.keys()]))];
      const head = items.map(({ p, el }) => `<th scope="col"><div class="compare-head">${el?.querySelector('[data-compare-image]')?.outerHTML || ''}
        ${el?.querySelector('[data-compare-title]')?.outerHTML || `<h3>${esc(p.title)}</h3>`}${el?.querySelector('[data-compare-price]')?.innerHTML || ''}
        <p class="compare-head__stock">${esc(el?.querySelector('[data-compare-stock]')?.textContent.trim() || '')}</p>
        <button type="button" class="button button--link" data-compare-remove="${esc(p.url)}">${esc(body.dataset.remove)}</button></div></th>`).join('');
      const rows = labels.map((l) => {
        const vals = items.map((it) => it.specs.get(l) ?? '—');
        const same = vals.every((v) => v === vals[0]);
        return `<tr${same ? '' : ' class="is-different"'}><th scope="row" dir="auto">${esc(l)}</th>${vals.map((v) => `<td dir="auto">${v}</td>`).join('')}</tr>`;
      }).join('');
      body.innerHTML = `<div class="compare-table-wrap"><table class="compare-table"><thead><tr><td>${esc(body.dataset.feature)}</td>${head}</tr></thead><tbody>${rows}</tbody></table></div>`;
    } catch {
      body.innerHTML = `<p>${esc(body.dataset.error)}</p>`;
    }
  }
  render();
})();
