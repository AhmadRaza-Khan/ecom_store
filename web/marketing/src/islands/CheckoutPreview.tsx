import { useState } from "preact/hooks";
import { Icon } from "./Icon";

type Option = { id: string; label: string; price?: number; hint?: string };
type Labels = {
  title: string; contact: string; contactValue: string; name: string; nameValue: string; address: string; addressValue: string;
  city: string; cityValue: string; country: string; countryValue: string; delivery: string; payment: string; place: string;
  placed: string; placedCard: string; summary: string; subtotal: string; shipping: string; free: string; total: string; currency: string;
  deliveryOptions: readonly Option[]; paymentOptions: readonly Option[];
  items: readonly { name: string; ar: string; qty: number; price: number }[];
};

/** A one-page checkout as a buyer sees it (nothing is sent anywhere). */
export default function CheckoutPreview({ l, eyebrow, thumbs, locale }: { l: Labels; eyebrow: string; thumbs: string[]; locale: "en" | "ar" }) {
  const [delivery, setDelivery] = useState(l.deliveryOptions[0]!.id);
  const [payment, setPayment] = useState(l.paymentOptions[0]!.id);
  const [placed, setPlaced] = useState(false);
  const fmt = (n: number) => `${l.currency} ${new Intl.NumberFormat(locale === "ar" ? "ar-QA" : "en").format(n)}`;
  const subtotal = l.items.reduce((s, i) => s + i.price * i.qty, 0);
  const ship = l.deliveryOptions.find((o) => o.id === delivery)?.price ?? 0;
  return (
    <div class="checkout-grid">
      <form class="checkout-form" onSubmit={(e) => { e.preventDefault(); setPlaced(true); }}>
        <span class="eyebrow">{eyebrow}</span>
        <div class="checkout-title">{l.title}</div>
        <div class="field"><label for="co-contact">{l.contact}</label><input id="co-contact" value={l.contactValue} readOnly /></div>
        <div class="field"><label for="co-name">{l.name}</label><input id="co-name" value={l.nameValue} readOnly /></div>
        <div class="field"><label for="co-address">{l.address}</label><input id="co-address" value={l.addressValue} readOnly /></div>
        <div class="field-row">
          <div class="field"><label for="co-city">{l.city}</label><input id="co-city" value={l.cityValue} readOnly /></div>
          <div class="field"><label for="co-country">{l.country}</label><input id="co-country" value={l.countryValue} readOnly /></div>
        </div>
        <fieldset class="pay-options">
          <legend>{l.delivery}</legend>
          {l.deliveryOptions.map((o) => (
            <label class="pay-option" key={o.id}>
              <input type="radio" name="co-delivery" checked={delivery === o.id} onChange={() => { setDelivery(o.id); setPlaced(false); }} />
              {o.label}<small>{o.price ? fmt(o.price) : l.free}</small>
            </label>
          ))}
        </fieldset>
        <fieldset class="pay-options">
          <legend>{l.payment}</legend>
          {l.paymentOptions.map((o) => (
            <label class="pay-option" key={o.id}>
              <input type="radio" name="co-payment" checked={payment === o.id} onChange={() => { setPayment(o.id); setPlaced(false); }} />
              {o.label}<small>{o.hint}</small>
            </label>
          ))}
        </fieldset>
        <button class="btn" type="submit">{l.place}<Icon name="arrow-right" size={15} /></button>
        <p class="checkout-done" role="status" aria-live="polite">{placed && <><Icon name="check" size={16} />{payment === "cod" ? l.placed : l.placedCard}</>}</p>
      </form>
      <div class="checkout-summary">
        <span class="eyebrow">{l.summary}</span>
        {l.items.map((it, i) => (
          <div class="checkout-item" key={it.name}>
            <div class="checkout-thumb"><img src={thumbs[i % thumbs.length]} alt="" loading="lazy" decoding="async" width={112} height={112} /><span class="qty">{it.qty}</span></div>
            <div><b>{it.name}</b>{locale === "en" && <span class="ar" lang="ar" dir="rtl">{it.ar}</span>}</div>
            <span class="price">{fmt(it.price * it.qty)}</span>
          </div>
        ))}
        <div class="checkout-totals">
          <div><span>{l.subtotal}</span><b>{fmt(subtotal)}</b></div>
          <div><span>{l.shipping}</span><b>{ship ? fmt(ship) : l.free}</b></div>
          <div class="total"><span>{l.total}</span><b>{fmt(subtotal + ship)}</b></div>
        </div>
      </div>
    </div>
  );
}
