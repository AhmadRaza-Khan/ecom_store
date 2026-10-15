// Settings › Languages (specs 28 §1, §4): the storefront's languages and
// how prices, digits, dates and URLs show in each.
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Plus } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, confirmDialog, ErrorState, Input, Modal, Page, SaveBar, Select, SettingCheck, SettingRow, SettingRows, Skeleton, useToast } from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { BackToSettings } from "./Settings";

type Language = { code: string; name: string; endonym: string; dir: "ltr" | "rtl" };
type StoreLocale = Language & { published: boolean; primary: boolean };
type MoneyFormat = { money: string; money_with_currency: string };
type LocSettings = { arabic_digits: boolean; hijri_dates: boolean; translate_handles: boolean; money_formats: Record<string, MoneyFormat> };
type View = { locales: StoreLocale[]; available: Language[]; limit: number; settings: LocSettings };

export function LanguagesSettings() {
  const { t } = useI18n();
  const { id, handle, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "locales"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<View>(storePath(id!, "/locales")) });
  const refresh = () => { void qc.invalidateQueries({ queryKey: key }); void qc.invalidateQueries({ queryKey: ["store", id, "summary"] }); };
  const act = useMutation({
    mutationFn: (x: { method: string; path: string; body?: unknown; done: string }) => api(storePath(id!, x.path), { method: x.method, body: x.body }).then(() => x.done),
    onSuccess: (done) => { toast(done); refresh(); },
    onError: (e) => toast(e.message, true),
  });
  const [adding, setAdding] = useState(false);
  const [f, setF] = useState<LocSettings | null>(null);
  useEffect(() => { if (q.data) setF(q.data.settings); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<LocSettings>(storePath(id!, "/localization/settings"), { method: "PUT", body: f }),
    onSuccess: (s) => { qc.setQueryData(key, { ...q.data!, settings: s }); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  const edit = can("settings.general");
  if (q.isError) return <Page title={t("lang.title")} back={<BackToSettings />}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data || !f) return <Page title={t("lang.title")} back={<BackToSettings />} narrow><Card><Skeleton lines={5} /></Card></Page>;
  const v = q.data;
  const full = v.locales.length >= v.limit;
  const hasArabic = v.locales.some((l) => l.code === "ar");
  const storefront = summary.data?.storefront_url?.replace(/\/$/, "");
  const fmt = (code: string) => f.money_formats[code] ?? { money: "", money_with_currency: "" };
  const setFmt = (code: string, k: keyof MoneyFormat, val: string) =>
    setF({ ...f, money_formats: { ...f.money_formats, [code]: { ...fmt(code), [k]: val } } });

  return (
    <Page title={t("lang.title")} description={t("lang.description")} back={<BackToSettings />} narrow
      actions={<Link to="/store/$handle/storefront/translate" params={{ handle }}><Button>{t("lang.translate")}</Button></Link>}>
      {edit && <SaveBar dirty={JSON.stringify(f) !== JSON.stringify(v.settings)} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(v.settings)} />}
      <Card title={t("lang.languages")} description={t("lang.limit", { n: v.locales.length, limit: v.limit })}
        actions={edit && <Button size="sm" disabled={full || v.available.length === 0} onClick={() => setAdding(true)}><Plus className="size-4" />{t("lang.add")}</Button>}>
        <ul className="-my-2 divide-y divide-line">
          {v.locales.map((l) => (
            <li key={l.code} className="flex flex-wrap items-center gap-3 py-3">
              <div className="min-w-0 flex-1">
                <p className="font-medium text-ink">{l.name} <span className="font-normal text-ink-muted" dir={l.dir}>· {l.endonym}</span></p>
                <p className="text-xs text-ink-muted" dir="ltr">{storefront}{l.primary ? "/" : `/${l.code}/`}</p>
              </div>
              {l.primary ? <Badge tone="info">{t("lang.primary")}</Badge> : l.published ? <Badge tone="success">{t("lang.published")}</Badge> : <Badge>{t("lang.unpublished")}</Badge>}
              {edit && !l.primary && (
                <MenuButton label={<span className="px-1 text-sm">{t("lang.manage")}</span>}>
                  {(close) => {
                    const item = (label: string, run: () => void, danger = false) => (
                      <button type="button" role="menuitem" onClick={() => { close(); run(); }}
                        className={`block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-subtle ${danger ? "text-danger" : ""}`}>{label}</button>
                    );
                    return (
                      <>
                        {item(l.published ? t("lang.unpublish") : t("lang.publish"), () => act.mutate({ method: "PATCH", path: `/locales/${l.code}`, body: { published: !l.published },
                          done: l.published ? t("lang.unpublished_toast", { name: l.name }) : t("lang.published_toast", { name: l.name }) }))}
                        {l.published && item(t("lang.make_primary"), async () => {
                          if (await confirmDialog({ title: t("lang.primary_title", { name: l.name }), body: t("lang.primary_body"), confirmLabel: t("lang.make_primary") }))
                            act.mutate({ method: "PATCH", path: `/locales/${l.code}`, body: { primary: true }, done: t("lang.primary_toast", { name: l.name }) });
                        })}
                        {item(t("lang.remove"), async () => {
                          if (await confirmDialog({ title: t("lang.remove_title", { name: l.name }), body: t("lang.remove_body"), tone: "critical", confirmLabel: t("lang.remove") }))
                            act.mutate({ method: "DELETE", path: `/locales/${l.code}`, done: t("lang.removed_toast", { name: l.name }) });
                        }, true)}
                      </>
                    );
                  }}
                </MenuButton>
              )}
            </li>
          ))}
        </ul>
        {full && <p className="mt-3 text-xs text-ink-muted">{t("lang.limit_reached")}</p>}
      </Card>

      <Card title={t("lang.formats")} description={t("lang.formats_hint")}>
        <SettingRows>
          {hasArabic && <SettingCheck label={t("lang.arabic_digits")} description={t("lang.arabic_digits_hint")} checked={f.arabic_digits} disabled={!edit}
            onChange={(x) => setF({ ...f, arabic_digits: x })} />}
          {hasArabic && <SettingCheck label={t("lang.hijri")} description={t("lang.hijri_hint")} checked={f.hijri_dates} disabled={!edit}
            onChange={(x) => setF({ ...f, hijri_dates: x })} />}
          <SettingCheck label={t("lang.handles")} description={t("lang.handles_hint")} checked={f.translate_handles} disabled={!edit}
            onChange={(x) => setF({ ...f, translate_handles: x })} />
          {v.locales.map((l) => (
            <SettingRow key={l.code} group label={t("lang.money_for", { name: l.name })} description={t("lang.money_hint")}>
              <div className="grid gap-2 sm:grid-cols-2">
                <Input dir="ltr" aria-label={t("lang.money_label", { name: l.name })} placeholder={l.code === "ar" ? "{{amount}} ر.ق" : "QAR {{amount}}"}
                  value={fmt(l.code).money} disabled={!edit} onChange={(e) => setFmt(l.code, "money", e.target.value)} />
                <Input dir="ltr" aria-label={t("lang.money_code_label", { name: l.name })} placeholder={l.code === "ar" ? "{{amount}} ر.ق QAR" : "QAR {{amount}} QAR"}
                  value={fmt(l.code).money_with_currency} disabled={!edit} onChange={(e) => setFmt(l.code, "money_with_currency", e.target.value)} />
              </div>
            </SettingRow>
          ))}
        </SettingRows>
      </Card>
      {!hasArabic && <Banner tone="info">{t("lang.arabic_tip")}</Banner>}

      {adding && <AddLanguage options={v.available} onClose={() => setAdding(false)}
        onAdd={(code) => { setAdding(false); act.mutate({ method: "POST", path: "/locales", body: { locale: code }, done: t("lang.added_toast") }); }} />}
    </Page>
  );
}

function AddLanguage({ options, onClose, onAdd }: { options: Language[]; onClose: () => void; onAdd: (code: string) => void }) {
  const { t } = useI18n();
  const [code, setCode] = useState(options[0]?.code ?? "");
  return (
    <Modal open size="sm" title={t("lang.add")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!code} onClick={() => onAdd(code)}>{t("lang.add")}</Button></>}>
      <label className="block space-y-1.5 text-sm">
        <span className="font-medium">{t("lang.language")}</span>
        <Select value={code} onChange={(e) => setCode(e.target.value)}>
          {options.map((l) => <option key={l.code} value={l.code}>{l.name} — {l.endonym}</option>)}
        </Select>
      </label>
      <p className="text-xs text-ink-muted">{t("lang.add_hint")}</p>
    </Modal>
  );
}
