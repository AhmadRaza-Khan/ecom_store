import { useState } from "preact/hooks";
import type { StoreCopy } from "../i18n/storefront";
import { Icon } from "./Icon";
import { Storefront, type SectionId, type StoreImages } from "./Storefront";

type Labels = {
  title: string;
  hint: string;
  desktop: string;
  mobile: string;
  show: string;
  sections: Record<SectionId, string>;
};

const order: SectionId[] = ["announcement", "hero", "collection", "text", "footer"];

/** The visual editor, in miniature: pick a section, switch device and language. */
export default function EditorPreview({ labels, copy, images, startAr }: { labels: Labels; copy: { en: StoreCopy; ar: StoreCopy }; images: StoreImages; startAr: boolean }) {
  const [selected, setSelected] = useState<SectionId>("hero");
  const [mobile, setMobile] = useState(false);
  const [ar, setAr] = useState(startAr);
  return (
    <div class="editor-frame">
      <aside class="editor-sidebar">
        <div class="editor-title">{labels.title}</div>
        <p>{labels.hint}</p>
        <div class="editor-options" role="group" aria-label={labels.show}>
          {order.map((id) => (
            <button key={id} type="button" class="editor-option" aria-pressed={selected === id} onClick={() => setSelected(id)}>
              <span class="grip"><Icon name="grip" size={14} /></span>{labels.sections[id]}<span class="eye"><Icon name="eye" size={14} /></span>
            </button>
          ))}
        </div>
      </aside>
      <div class="editor-stage">
        <div class="lang-toggle" role="group" aria-label="EN / عربي">
          <button type="button" aria-pressed={!ar} onClick={() => setAr(false)}>EN</button>
          <button type="button" aria-pressed={ar} onClick={() => setAr(true)} lang="ar">عربي</button>
        </div>
        <div class="device-switch" role="group">
          <button type="button" aria-pressed={!mobile} onClick={() => setMobile(false)}><Icon name="monitor" size={13} />{labels.desktop}</button>
          <button type="button" aria-pressed={mobile} onClick={() => setMobile(true)}><Icon name="phone" size={13} />{labels.mobile}</button>
        </div>
        <div class={`preview-frame${mobile ? " mobile" : ""}`}>
          <Storefront copy={ar ? copy.ar : copy.en} ar={ar} style="sand" images={images} sections={order} selected={selected} />
        </div>
      </div>
    </div>
  );
}
