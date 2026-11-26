// Storefront › Translate (specs 28 §2): every translatable resource with
// progress, a side-by-side editor with outdated markers, automatic
// translation, and CSV export/import.
import { lazy, Suspense, useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Download, RefreshCw, Sparkles, TriangleAlert, Upload } from "lucide-react";
import { api, API_URL, ApiError, download, storePath } from "../../lib/api";
import { accessToken } from "../../lib/auth";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, cx, EmptyState, ErrorState, Input, Page, SaveBar, SegmentedViews, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

const RichText = lazy(() => import("../../components/RichText"));

type Field = { key: string; source: string; kind: "text" | "html" | "handle"; value: string; outdated: boolean };
type Resource = { type: string; id: string; locale: string; fields: Field[] };
type Summary = { type: string; id: string; title: string; fields: number; translated: number; outdated: number };
type Locale = { code: string; name: string; endonym: string; dir: "ltr" | "rtl"; published: boolean; primary: boolean };

const TYPES = ["product", "collection", "page", "blog", "article", "menu", "policy", "shop", "theme", "theme_strings", "shipping_rate", "payment_method", "search_filter"] as const;

export function TranslatePage() {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const toast = useToast();
  const qc = useQueryClient();
  const locales = useQuery({ queryKey: ["store", id, "locales"], enabled: !!id && can("settings.general"),
    queryFn: () => api<{ locales: Locale[] }>(storePath(id!, "/locales")) });
  const targets = (locales.data?.locales ?? []).filter((l) => !l.primary);
  const [locale, setLocale] = useState("");
  useEffect(() => { if (!locale && targets.length) setLocale(targets.find((l) => l.code === "ar")?.code ?? targets[0].code); }, [targets, locale]);
  const [type, setType] = useState<(typeof TYPES)[number]>("product");
  const [q, setQ] = useState("");
  const [status, setStatus] = useState<"" | "untranslated" | "outdated">("");
  const [selected, setSelected] = useState<string | null>(null);
  const list = useQuery({
    queryKey: ["store", id, "translations", type, locale, q, status], enabled: !!id && !!locale,
    queryFn: () => api<{ data: Summary[] }>(storePath(id!, `/translations/resources?${new URLSearchParams({ type, locale, q, status })}`)).then((r) => r.data),
  });
  useEffect(() => { setSelected(null); }, [type, locale]);
  const importRef = useRef<HTMLInputElement>(null);
  const lang = targets.find((l) => l.code === locale);

  const doImport = async (file: File) => {
    try {
      const res = await fetch(`${API_URL}${storePath(id!, "/translations/import")}`, {
        method: "POST", body: file, headers: { Authorization: `Bearer ${await accessToken()}`, "Content-Type": "text/csv" },
      });
      const body = await res.json().catch(() => ({}));
      if (!res.ok) throw new ApiError(res.status, body);
      toast(t("tr.imported", { n: body.updated ?? 0, skipped: body.skipped ?? 0 }));
      if (body.errors?.length) toast(body.errors.slice(0, 3).join(" · "), true);
      void qc.invalidateQueries({ queryKey: ["store", id, "translations"] });
    } catch (e) { toast((e as Error).message, true); }
  };

  if (locales.isError) return <Page title={t("translate.title")}><ErrorState error={locales.error} retry={() => locales.refetch()} /></Page>;
  if (locales.data && targets.length === 0) {
    return (
      <Page title={t("translate.title")}>
        <Card><EmptyState title={t("tr.no_languages")} body={t("tr.no_languages_body")}
          action={<Link to="/store/$handle/settings/languages" params={{ handle }}><Button variant="primary">{t("tr.add_language")}</Button></Link>} /></Card>
      </Page>
    );
  }
  return (
    <Page title={t("translate.title")} description={t("tr.description")}
      actions={<>
        <input ref={importRef} type="file" accept=".csv,text/csv" hidden onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ""; if (f) void doImport(f); }} />
        <Button onClick={() => importRef.current?.click()}><Upload className="size-4" />{t("tr.import")}</Button>
        <Button disabled={!locale} onClick={() => void download(storePath(id!, `/translations/export?locale=${locale}`), `translations-${locale}.csv`).catch((e) => toast((e as Error).message, true))}>
          <Download className="size-4" />{t("tr.export")}</Button>
      </>}>
      <div className="flex flex-wrap items-center gap-2">
        <Select aria-label={t("tr.language")} value={locale} onChange={(e) => setLocale(e.target.value)} className="w-auto">
          {targets.map((l) => <option key={l.code} value={l.code}>{l.name} — {l.endonym}{l.published ? "" : ` (${t("lang.unpublished")})`}</option>)}
        </Select>
        <Select aria-label={t("tr.content")} value={type} onChange={(e) => setType(e.target.value as (typeof TYPES)[number])} className="w-auto">
          {TYPES.map((x) => <option key={x} value={x}>{t(`tr.type.${x}` as Key)}</option>)}
        </Select>
        <SegmentedViews label={t("tr.status")} value={status} onChange={setStatus}
          items={[{ value: "", label: t("tr.all") }, { value: "untranslated", label: t("tr.untranslated") }, { value: "outdated", label: t("tr.outdated") }]} />
      </div>
      <div className="grid gap-4 lg:grid-cols-[minmax(0,320px)_minmax(0,1fr)]">
        <Card className="self-start overflow-hidden">
          <div className="-m-5">
            <div className="border-b border-line p-3"><Input type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("tr.search")} aria-label={t("tr.search")} /></div>
            {list.isPending ? <div className="p-4"><Skeleton lines={6} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : (
              <ul className="max-h-[70vh] divide-y divide-line overflow-y-auto">
                {(list.data ?? []).map((r) => {
                  const pct = r.fields ? Math.round((r.translated / r.fields) * 100) : 0;
                  return (
                    <li key={r.id}>
                      <button type="button" onClick={() => setSelected(r.id)} aria-pressed={selected === r.id}
                        className={cx("w-full px-4 py-3 text-start", selected === r.id ? "bg-brand-tint" : "hover:bg-subtle")}>
                        <span className="flex items-center justify-between gap-2">
                          <span className="truncate text-sm font-medium" dir="auto">{r.title}</span>
                          {r.outdated > 0 && <Badge tone="warning">{t("tr.n_outdated", { n: r.outdated })}</Badge>}
                        </span>
                        <span className="mt-1.5 flex items-center gap-2">
                          <span className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted"><span className="block h-full rounded-full bg-brand" style={{ width: `${pct}%` }} /></span>
                          <span className="w-16 text-end text-xs text-ink-muted">{r.translated}/{r.fields}</span>
                        </span>
                      </button>
                    </li>
                  );
                })}
                {list.data?.length === 0 && <li className="p-6 text-center text-sm text-ink-muted">{t("tr.none")}</li>}
              </ul>
            )}
          </div>
        </Card>
        {selected && lang ? <Editor key={`${type}-${selected}-${locale}`} type={type} rid={selected} lang={lang} />
          : <Card><p className="py-10 text-center text-sm text-ink-muted">{t("tr.pick")}</p></Card>}
      </div>
    </Page>
  );
}

// Field labels: stable keys made readable.
function fieldLabel(key: string, source: string, t: (k: Key, v?: Record<string, string | number>) => string): string {
  const known: Record<string, Key> = { title: "tr.f.title", body_html: "tr.f.body", seo_title: "tr.f.seo_title", seo_description: "tr.f.seo_description",
    handle: "tr.f.handle", summary_html: "tr.f.summary", image_alt: "tr.f.image_alt", name: "tr.f.name", description: "tr.f.description",
    label: "tr.f.label", instructions: "tr.f.instructions", home_title: "tr.f.home_title", home_description: "tr.f.home_description",
    password_message: "tr.f.password_message" };
  if (known[key]) return t(known[key]);
  let m = /^option(\d)\.name$/.exec(key);
  if (m) return t("tr.f.option_name", { n: m[1] });
  m = /^option(\d)\.value:(.*)$/.exec(key);
  if (m) return t("tr.f.option_value", { n: m[1], value: m[2] });
  if (key.startsWith("item:")) return t("tr.f.menu_item", { name: source });
  if (key.includes("/settings/")) {
    const [where, setting] = key.split("/settings/");
    const parts = where.split("/").filter((p) => p !== "sections" && p !== "blocks");
    const file = parts.shift()!.replace(/^templates\//, "").replace(/^sections\//, "").replace(/\.json$/, "");
    return [file, ...parts.slice(1), setting].join(" › ");
  }
  return key;
}

function Editor({ type, rid, lang }: { type: string; rid: string; lang: Locale }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const qc = useQueryClient();
  const key = ["store", id, "translation", type, rid, lang.code];
  const q = useQuery({ queryKey: key, queryFn: () => api<Resource>(storePath(id!, `/translations?${new URLSearchParams({ resource_type: type, resource_id: rid, locale: lang.code })}`)) });
  const [vals, setVals] = useState<Record<string, string>>({});
  const [remount, setRemount] = useState(0);
  const base = useMemo(() => Object.fromEntries((q.data?.fields ?? []).map((f) => [f.key, f.value])), [q.data]);
  useEffect(() => { setVals(base); setRemount((n) => n + 1); }, [base]);
  const dirtyKeys = Object.keys(vals).filter((k) => (vals[k] ?? "") !== (base[k] ?? ""));
  const after = (r: Resource) => {
    qc.setQueryData(key, r);
    void qc.invalidateQueries({ queryKey: ["store", id, "translations"] });
  };
  const save = useMutation({
    mutationFn: () => api<Resource>(storePath(id!, "/translations"), { method: "PUT",
      body: { resource_type: type, resource_id: rid, locale: lang.code, values: Object.fromEntries(dirtyKeys.map((k) => [k, vals[k] ?? ""])) } }),
    onSuccess: (r) => { after(r); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  const auto = useMutation({
    mutationFn: (outdated: boolean) => api<Resource>(storePath(id!, "/translations/auto"), { body: { resource_type: type, resource_id: rid, locale: lang.code, outdated } }),
    onSuccess: (r) => { after(r); toast(t("tr.auto_done")); },
    onError: (e) => toast(e.message, true),
  });
  // A source change makes a translation outdated; saving it again (unchanged) marks it current.
  const confirm = useMutation({
    mutationFn: (f: Field) => api<Resource>(storePath(id!, "/translations"), { method: "PUT",
      body: { resource_type: type, resource_id: rid, locale: lang.code, values: { [f.key]: f.value } } }),
    onSuccess: (r) => { after(r); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  if (q.isError) return <Card><ErrorState error={q.error} retry={() => q.refetch()} /></Card>;
  if (!q.data) return <Card><Skeleton lines={8} /></Card>;
  const outdated = q.data.fields.filter((f) => f.outdated).length;
  return (
    <Card title={t("tr.editing", { lang: lang.name })}
      actions={<div className="flex gap-2">
        {outdated > 0 && <Button size="sm" loading={auto.isPending && auto.variables === true} onClick={() => auto.mutate(true)}><RefreshCw className="size-3.5" />{t("tr.auto_outdated")}</Button>}
        <Button size="sm" loading={auto.isPending && auto.variables === false} onClick={() => auto.mutate(false)}><Sparkles className="size-3.5" />{t("tr.auto")}</Button>
      </div>}>
      <SaveBar dirty={dirtyKeys.length > 0} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => { setVals(base); setRemount((n) => n + 1); }} />
      {lang.code === "ar" && <Banner tone="info">{t("tr.arabic_review")}</Banner>}
      {q.data.fields.length === 0 && <p className="py-6 text-center text-sm text-ink-muted">{t("tr.nothing")}</p>}
      <div className="mt-3 divide-y divide-line">
        {q.data.fields.map((f) => (
          <div key={f.key} className="grid gap-3 py-4 md:grid-cols-2">
            <div className="min-w-0 space-y-1">
              <div className="flex items-center gap-2 text-xs font-medium text-ink-muted">
                <span className="truncate" title={f.key}>{fieldLabel(f.key, f.source, t)}</span>
                {f.outdated && <Badge tone="warning"><TriangleAlert className="size-3" />{t("tr.outdated_badge")}</Badge>}
              </div>
              {f.kind === "html"
                // nosemgrep: react-dangerously-set-inner-html -- the API sanitizes html sources (localize.Get)
                ? <div className="prose-sm max-h-48 overflow-y-auto rounded-[10px] bg-subtle px-3 py-2 text-sm" dir="auto" dangerouslySetInnerHTML={{ __html: f.source }} />
                : <p className="rounded-[10px] bg-subtle px-3 py-2 text-sm" dir="auto">{f.source || "—"}</p>}
            </div>
            <div className="min-w-0 space-y-1" dir={lang.dir}>
              <span className="block text-xs font-medium text-ink-muted">{lang.endonym}</span>
              {f.kind === "html" ? (
                <div className="rounded-[10px] border border-line-strong bg-white">
                  <Suspense fallback={<Skeleton lines={2} />}>
                    <RichText key={`${f.key}-${remount}`} value={vals[f.key] ?? ""} label={fieldLabel(f.key, f.source, t)} onChange={(h) => setVals((v) => ({ ...v, [f.key]: h }))} />
                  </Suspense>
                </div>
              ) : f.source.length > 80 ? (
                <Textarea rows={3} lang={lang.code} value={vals[f.key] ?? ""} onChange={(e) => setVals({ ...vals, [f.key]: e.target.value })} aria-label={fieldLabel(f.key, f.source, t)} />
              ) : (
                <Input lang={lang.code} dir={f.kind === "handle" ? "auto" : undefined} value={vals[f.key] ?? ""} onChange={(e) => setVals({ ...vals, [f.key]: e.target.value })}
                  aria-label={fieldLabel(f.key, f.source, t)} placeholder={f.kind === "handle" ? t("tr.handle_hint") : ""} />
              )}
              {f.outdated && vals[f.key] === f.value && (
                <button type="button" className="text-xs text-brand hover:underline" disabled={confirm.isPending} onClick={() => confirm.mutate(f)}>{t("tr.still_correct")}</button>
              )}
            </div>
          </div>
        ))}
      </div>
    </Card>
  );
}
