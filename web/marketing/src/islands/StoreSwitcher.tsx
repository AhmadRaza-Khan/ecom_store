import { useState } from "preact/hooks";
import type { StoreCopy, Style } from "../i18n/storefront";
import { Storefront, type StoreImages } from "./Storefront";

export type StyleView = { id: Style; name: string; text: string; copy: StoreCopy; ar: boolean; images: StoreImages };

/** The home page's theme showcase: Sahil's three styles as tabs. */
export default function StoreSwitcher({ styles, tabsLabel, styleLabel }: { styles: StyleView[]; tabsLabel: string; styleLabel: string }) {
  const [active, setActive] = useState(0);
  const s = styles[active]!;
  const onKey = (e: KeyboardEvent) => {
    const step = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (!step) return;
    const rtl = document.documentElement.dir === "rtl";
    const next = (active + (rtl ? -step : step) + styles.length) % styles.length;
    setActive(next);
    (document.getElementById(`style-tab-${styles[next]!.id}`) as HTMLElement | null)?.focus();
  };
  return (
    <>
      <div class="store-tabs" role="tablist" aria-label={tabsLabel} onKeyDown={onKey}>
        {styles.map((x, i) => (
          <button key={x.id} id={`style-tab-${x.id}`} type="button" role="tab" class="store-tab" aria-selected={i === active}
            aria-controls="style-panel" tabIndex={i === active ? 0 : -1} onClick={() => setActive(i)}>{x.name}</button>
        ))}
      </div>
      <div class="store-showcase" role="tabpanel" id="style-panel" aria-labelledby={`style-tab-${s.id}`}>
        <div class="store-info">
          <span class="eyebrow">{styleLabel.replace("{style}", s.name)}</span>
          <p class="store-name">{s.copy.name}</p>
          <p>{s.text}</p>
          <div class="preset-list" aria-hidden="true">
            <span class="preset-dot" style={{ background: `var(--${s.id}-bg)` }} />
            <span class="preset-dot" style={{ background: `var(--${s.id}-ink)` }} />
            <span class="preset-dot" style={{ background: `var(--${s.id}-accent)` }} />
          </div>
        </div>
        <Storefront copy={s.copy} ar={s.ar} style={s.id} images={s.images} />
      </div>
    </>
  );
}
