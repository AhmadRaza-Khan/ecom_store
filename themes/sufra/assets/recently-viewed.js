/* Recently viewed products (store feature "related_products"). */
(() => {
  if (customElements.get('recently-viewed')) return;
  const KEY = 'sooquna:recently-viewed';
  const read = () => { try { return JSON.parse(localStorage.getItem(KEY) || '[]'); } catch { return []; } };
  const write = (l) => { try { localStorage.setItem(KEY, JSON.stringify(l.slice(0, 13))); } catch { /* storage off */ } };
  class RecentlyViewed extends HTMLElement {
    connectedCallback() {
      if (this.dataset.done) return;
      const current = this.dataset.current;
      const list = read().filter((id) => id !== current);
      if (current) write([current, ...list]);
      if (!list.length) return;
      const u = new URL(location.href);
      u.search = '';
      u.searchParams.set('section_id', this.dataset.section);
      u.searchParams.set('recent_ids', list.slice(0, Number(this.dataset.limit || 4)).join(','));
      fetch(u).then((r) => r.text()).then((html) => {
        const fresh = new DOMParser().parseFromString(html, 'text/html').querySelector('recently-viewed');
        if (fresh) { fresh.dataset.done = '1'; this.replaceWith(fresh); }
      });
    }
  }
  customElements.define('recently-viewed', RecentlyViewed);
})();
