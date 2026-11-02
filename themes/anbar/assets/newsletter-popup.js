/* Newsletter pop-up (store feature "newsletter_capture"). */
(() => {
  if (customElements.get('newsletter-popup')) return;
  const KEY = 'sooquna:popup-seen';
  class NewsletterPopup extends HTMLElement {
    connectedCallback() {
      this.dialog = this.querySelector('dialog');
      this.hidden = false;
      this.querySelector('[data-popup-close]')?.addEventListener('click', () => this.close());
      this.dialog.addEventListener('click', (e) => { if (e.target === this.dialog) this.close(); });
      const signedUp = /[?&](customer_posted|contact_posted)=true/.test(location.search) && location.hash.includes('newsletter');
      if (signedUp) { this.querySelector('[data-popup-code]')?.removeAttribute('hidden'); this.dialog.showModal(); return; }
      if (this.dataset.design === 'true') return;
      let seen = 0;
      try { seen = Number(localStorage.getItem(KEY) || 0); } catch { /* storage off */ }
      if (Date.now() - seen < Number(this.dataset.days || 14) * 864e5) return;
      setTimeout(() => { if (!document.querySelector('dialog[open]')) this.dialog.showModal(); }, Number(this.dataset.delay || 8) * 1000);
    }
    close() {
      this.dialog.close();
      try { localStorage.setItem(KEY, String(Date.now())); } catch { /* storage off */ }
    }
  }
  customElements.define('newsletter-popup', NewsletterPopup);
})();
