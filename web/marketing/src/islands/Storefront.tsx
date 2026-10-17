import type { StoreCopy, Style } from "../i18n/storefront";

// A storefront in the Sahil theme's styles (Sand, Night, Bloom): the theme
// showcase, the editor preview and the Arabic page use it.
export type SectionId = "announcement" | "hero" | "collection" | "text" | "footer";
export type StoreImages = { hero: string; products: string[] };

type Props = {
  copy: StoreCopy;
  ar: boolean;
  style: Style;
  images: StoreImages;
  sections?: readonly SectionId[];
  selected?: SectionId;
};

export function Storefront({ copy, ar, style, images, sections = ["announcement", "hero", "collection"], selected }: Props) {
  const block = (id: SectionId) => `sf-block${selected === id ? " selected" : ""}`;
  return (
    <div class={`storefront ${style}`} dir={ar ? "rtl" : "ltr"} lang={ar ? "ar" : "en"} aria-hidden="true">
      {sections.includes("announcement") && <div class={`${block("announcement")} sf-banner`}>{copy.announcement}</div>}
      <div class="sf-top">
        <span class="sf-logo">{copy.name}</span>
        <span class="sf-nav">{copy.nav.map((n) => <span key={n}>{n}</span>)}</span>
        <span class="sf-lang"><span class={ar ? "" : "on"}>EN</span><span class={ar ? "on" : ""}>عربي</span></span>
      </div>
      {sections.filter((id) => id !== "announcement").map((id) => {
        switch (id) {
          case "hero":
            return (
              <div key={id} class={`${block(id)} sf-hero`}>
                <div class="sf-hero-copy">
                  <small>{copy.heroEyebrow}</small>
                  <strong>{copy.heroTitle}</strong>
                  <span class="sf-btn">{copy.heroButton}</span>
                </div>
                <div class="sf-hero-img"><img src={images.hero} alt="" loading="lazy" decoding="async" width={480} height={480} /></div>
              </div>
            );
          case "text":
            return <div key={id} class={`${block(id)} sf-text`}><strong>{copy.textTitle}</strong><p>{copy.textBody}</p></div>;
          case "collection":
            return (
              <div key={id} class={`${block(id)} sf-products`}>
                {copy.products.map((p, i) => (
                  <div class="sf-card" key={p.name}>
                    <div class="img"><img src={images.products[i % images.products.length]} alt="" loading="lazy" decoding="async" width={240} height={300} /></div>
                    <b>{p.name}</b>
                    <span>{p.price}</span>
                    {p.badge && <span class="badge">{p.badge}</span>}
                  </div>
                ))}
              </div>
            );
          case "footer":
            return <div key={id} class={`${block(id)} sf-text`}><p>© {copy.name}</p></div>;
          default:
            return null;
        }
      })}
    </div>
  );
}
