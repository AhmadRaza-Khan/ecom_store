import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { fromLocalInput, toLocalInput, type Visibility } from "../../lib/content";
import { Button, Card, Field, Input, Select, Textarea } from "../../components/ui";

// VisibilityCard: the Visible / Hidden radio with an optional
// "Set visibility date" (scheduled publishing).
export function VisibilityCard({ visible, publishAt, publishedAt, unpublishAt, onUnpublish, disabled, onChange }: {
  visible: boolean; publishAt: string | null; publishedAt: string | null; disabled?: boolean;
  onChange: (v: { visible: boolean; publish_at: string | null }) => void;
  // "Hide on" (specs-v2/57): when shown or scheduled, a time it's hidden again.
  unpublishAt?: string | null; onUnpublish?: (v: string | null) => void;
}) {
  const { t, date } = useI18n();
  const [dating, setDating] = useState(!!publishAt);
  const [hiding, setHiding] = useState(!!unpublishAt);
  return (
    <Card title={t("vis.title")}>
      <div className="space-y-2 text-sm">
        <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={visible} onChange={() => { setDating(false); onChange({ visible: true, publish_at: null }); }} />
          {t("vis.visible")}{visible && publishedAt && <span className="text-stone-500">· {t("vis.visible_since", { date: date(publishedAt) })}</span>}</label>
        <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={!visible} onChange={() => onChange({ visible: false, publish_at: publishAt })} />
          {t(publishAt ? "vis.scheduled" : "vis.hidden")}</label>
        {!visible && (dating ? (
          <div className="space-y-1 ps-6">
            <Input type="datetime-local" disabled={disabled} value={toLocalInput(publishAt)} onChange={(e) => onChange({ visible: false, publish_at: fromLocalInput(e.target.value) })} />
            <Button variant="plain" onClick={() => { setDating(false); onChange({ visible: false, publish_at: null }); }}>{t("vis.clear_date")}</Button>
          </div>
        ) : !disabled && <button type="button" className="ps-6 text-blue-700 hover:underline" onClick={() => setDating(true)}>{t("vis.set_date")}</button>)}
        {onUnpublish && (visible || publishAt) && (hiding ? (
          <div className="space-y-1 border-t border-stone-100 pt-2">
            <Field label={t("vis.hide_on")} hint={t("vis.hide_on_hint")}>
              <Input type="datetime-local" disabled={disabled} value={toLocalInput(unpublishAt ?? null)} onChange={(e) => onUnpublish(fromLocalInput(e.target.value))} />
            </Field>
            <Button variant="plain" onClick={() => { setHiding(false); onUnpublish(null); }}>{t("vis.clear_date")}</Button>
          </div>
        ) : !disabled && <button type="button" className="text-blue-700 hover:underline" onClick={() => setHiding(true)}>{t("vis.set_hide_date")}</button>)}
      </div>
    </Card>
  );
}

export const visibilityLabel = (v: Visibility) => (`vis.${v}` as const);

// TemplateCard picks the live theme's alternate template (and, for pages,
// a custom page from custom_pages/).
export function TemplateCard({ type, suffix, customPage, disabled, onChange }: {
  type: "page" | "blog" | "article"; suffix: string; customPage?: string; disabled?: boolean;
  onChange: (v: { template_suffix: string; custom_page_name: string }) => void;
}) {
  const { t } = useI18n();
  const { id } = useStore();
  const list = useQuery({ queryKey: ["store", id, "theme-templates", type], enabled: !!id,
    queryFn: () => api<{ suffixes: string[]; custom_pages: string[] }>(storePath(id!, `/theme-templates?type=${type}`)) });
  const value = customPage ? `custom:${customPage}` : suffix;
  const suffixes = list.data?.suffixes ?? [];
  const customs = list.data?.custom_pages ?? [];
  return (
    <Card title={t("template.title")}>
      <Select dir="ltr" value={value} disabled={disabled} onChange={(e) => {
        const v = e.target.value;
        onChange(v.startsWith("custom:") ? { template_suffix: "", custom_page_name: v.slice(7) } : { template_suffix: v, custom_page_name: "" });
      }}>
        <option value="">{t("template.default", { type })}</option>
        {suffixes.map((s) => <option key={s} value={s}>{type}.{s}</option>)}
        {suffix && !suffixes.includes(suffix) && <option value={suffix}>{type}.{suffix}</option>}
        {customs.map((c) => <option key={c} value={`custom:${c}`}>{t("template.custom_page", { name: c })}</option>)}
      </Select>
      {customs.length > 0 && <p className="mt-2 text-xs text-stone-500">{t("template.custom_page_hint")}</p>}
    </Card>
  );
}

// SeoCard: the search engine listing preview with its fields.
export function SeoCard({ title, description, handle, fallbackTitle, fallbackDescription, pathPrefix, origin, disabled, handleError, onChange }: {
  title: string; description: string; handle: string; fallbackTitle: string; fallbackDescription: string; pathPrefix: string;
  origin?: string; disabled?: boolean; handleError?: string;
  onChange: (v: { seo_title?: string; seo_description?: string; handle?: string }) => void;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const shownTitle = title || fallbackTitle;
  const shownDesc = description || fallbackDescription.replace(/<[^>]*>/g, " ").replace(/\s+/g, " ").trim().slice(0, 160);
  return (
    <Card title={t("pages.seo_preview")} actions={!disabled && <Button variant="plain" onClick={() => setOpen(!open)}>{t("common.edit")}</Button>}>
      {shownTitle ? (
        <div className="space-y-0.5">
          <div className="text-[13px] text-stone-600" dir="ltr">{(origin ?? "").replace(/^https?:\/\//, "")}{pathPrefix}{handle}</div>
          <div className="text-lg leading-snug text-blue-800">{shownTitle}</div>
          {shownDesc && <p className="line-clamp-2 text-sm text-stone-600">{shownDesc}</p>}
        </div>
      ) : <p className="text-sm text-stone-600">{t("pages.seo_hint")}</p>}
      {(open || handleError) && (
        <div className="mt-4 space-y-3 border-t border-stone-200 pt-4">
          <Field label={t("product.seo_title")} hint={t("pages.seo_title_count", { count: title.length })}>
            <Input value={title} maxLength={255} disabled={disabled} placeholder={fallbackTitle} onChange={(e) => onChange({ seo_title: e.target.value })} />
          </Field>
          <Field label={t("product.seo_description")} hint={t("pages.seo_description_count", { count: description.length })}>
            <Textarea rows={3} value={description} disabled={disabled} onChange={(e) => onChange({ seo_description: e.target.value })} />
          </Field>
          <Field label={t("product.seo_handle")} hint={t("pages.handle_hint")} error={handleError}>
            <div className="flex items-center gap-1" dir="ltr">
              <span className="text-sm text-stone-500">{pathPrefix}</span>
              <Input value={handle} disabled={disabled} onChange={(e) => onChange({ handle: e.target.value.toLowerCase() })} />
            </div>
          </Field>
        </div>
      )}
    </Card>
  );
}

// Bulk selection for list pages.
export function useSelection() {
  const [sel, setSel] = useState<Set<string>>(new Set());
  return {
    sel,
    has: (id: string) => sel.has(id),
    toggle: (id: string) => setSel((s) => { const n = new Set(s); if (n.has(id)) n.delete(id); else n.add(id); return n; }),
    setAll: (ids: string[], on: boolean) => setSel(on ? new Set(ids) : new Set()),
    clear: () => setSel(new Set()),
  };
}
