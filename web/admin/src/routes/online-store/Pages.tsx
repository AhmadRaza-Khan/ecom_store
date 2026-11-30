import { lazy, Suspense, useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { visibilityOf, type ContentPage } from "../../lib/content";
import { Badge, Banner, BulkBar, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Page, SaveBar, SegmentedViews, Skeleton, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { useDebounced } from "../products/ProductList";
import { SeoCard, TemplateCard, useSelection, VisibilityCard } from "../content/shared";
import { SampleBadge, useSampleIds } from "../../components/SampleData";

const RichText = lazy(() => import("../../components/RichText"));

// Storefront > Pages.
export function PageList() {
  const { t, relative } = useI18n();
  const { id, handle } = useStore();
  const sampleIds = useSampleIds("page");
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = useState("");
  const [vis, setVis] = useState<"" | "visible" | "hidden">("");
  const q = useDebounced(search);
  const sel = useSelection();
  const list = useQuery({ queryKey: ["store", id, "pages", q, vis], enabled: !!id,
    queryFn: () => api<{ data: ContentPage[]; total: number }>(storePath(id!, `/pages?limit=250&q=${encodeURIComponent(q)}&visibility=${vis}`)) });
  const bulk = useMutation({
    mutationFn: (action: "show" | "hide" | "delete") => api(storePath(id!, "/pages/bulk"), { body: { action, ids: [...sel.sel] } }),
    onSuccess: () => { sel.clear(); qc.invalidateQueries({ queryKey: ["store", id, "pages"] }); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  const rows = list.data?.data ?? [];
  const add = <Link to="/store/$handle/storefront/pages/$pageId" params={{ handle, pageId: "new" }}><Button variant="primary">{t("pages.add")}</Button></Link>;
  if (list.isSuccess && rows.length === 0 && !q && !vis) {
    return <Page title={t("pages.title")} actions={add}><Card><EmptyState title={t("pages.empty_title")} body={t("pages.empty_body")} action={add} /></Card></Page>;
  }
  const allOn = rows.length > 0 && rows.every((p) => sel.has(p.id));
  return (
    <Page title={t("pages.title")} actions={add}>
      <Card>
        <div className="-m-5">
          <div className="flex flex-wrap items-center gap-2 border-b border-stone-200 p-3">
            <SegmentedViews label={t("pages.title")} value={vis} onChange={setVis}
              items={(["", "visible", "hidden"] as const).map((v) => ({ value: v, label: t(v ? `pages.filter.${v}` : "pages.filter.all") }))} />
            <Input type="search" className="min-w-40 flex-1" placeholder={t("common.search")} value={search} onChange={(e) => setSearch(e.target.value)} />
          </div>
          {sel.sel.size > 0 && (
            <BulkBar label={t("pages.selected", { count: sel.sel.size })} onClear={() => sel.clear()}>
              <Button onClick={() => bulk.mutate("show")} loading={bulk.isPending}>{t("pages.show")}</Button>
              <Button onClick={() => bulk.mutate("hide")} loading={bulk.isPending}>{t("pages.hide")}</Button>
              <Button variant="critical" onClick={async () => {
                if (await confirmDialog({ title: t("pages.delete_confirm", { count: sel.sel.size }), body: t("pages.delete_body"), confirmLabel: t("common.delete"), tone: "critical" })) bulk.mutate("delete");
              }}>{t("common.delete")}</Button>
            </BulkBar>
          )}
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : (
            <div className="overflow-x-auto"><table className="data-table w-full text-sm">
              <thead className="border-b border-stone-200 text-start text-xs text-stone-500">
                <tr>
                  <th className="w-10 px-4 py-2"><input type="checkbox" aria-label={t("common.select_all")} checked={allOn} onChange={(e) => sel.setAll(rows.map((p) => p.id), e.target.checked)} /></th>
                  <th className="py-2 text-start font-medium">{t("pages.col.title")}</th>
                  <th className="hidden px-4 py-2 text-start font-medium sm:table-cell">{t("pages.col.updated")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rows.map((p) => {
                  const v = visibilityOf(p);
                  return (
                    <tr key={p.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/storefront/pages/$pageId", params: { handle, pageId: p.id } })}>
                      <td className="px-4 py-3" onClick={(e) => e.stopPropagation()}><input type="checkbox" aria-label={p.title} checked={sel.has(p.id)} onChange={() => sel.toggle(p.id)} /></td>
                      <td className="py-3">
                        <div className="flex items-center gap-2"><span className="font-medium">{p.title}</span><SampleBadge show={sampleIds.has(p.id)} />
                          {v !== "visible" && <Badge tone={v === "scheduled" ? "info" : "neutral"}>{t(`vis.${v}`)}</Badge>}</div>
                        <div className="text-xs text-stone-500" dir="ltr">/pages/{p.handle}</div>
                      </td>
                      <td className="hidden px-4 py-3 text-stone-600 sm:table-cell">{relative(p.updated_at)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table></div>
          )}
        </div>
      </Card>
    </Page>
  );
}

type Form = { title: string; handle: string; body_html: string; template_suffix: string; custom_page_name: string; visible: boolean;
  publish_at: string | null; unpublish_at: string | null; seo_title: string; seo_description: string; version: number };
const emptyForm = (): Form => ({ title: "", handle: "", body_html: "", template_suffix: "", custom_page_name: "", visible: true, publish_at: null, unpublish_at: null,
  seo_title: "", seo_description: "", version: 0 });
const toForm = (p: ContentPage): Form => ({ title: p.title, handle: p.handle, body_html: p.body_html, template_suffix: p.template_suffix,
  custom_page_name: p.custom_page_name, visible: p.visible, publish_at: p.publish_at, unpublish_at: p.unpublish_at ?? null, seo_title: p.seo_title, seo_description: p.seo_description, version: p.version });

export function PageEditor() {
  const { t } = useI18n();
  const { id, handle, summary } = useStore();
  const { pageId } = useParams({ strict: false }) as { pageId: string };
  const isNew = pageId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const page = useQuery({ queryKey: ["store", id, "page", pageId], enabled: !!id && !isNew, queryFn: () => api<ContentPage>(storePath(id!, `/pages/${pageId}`)) });
  const [form, setForm] = useState<Form>(emptyForm);
  const [base, setBase] = useState<Form>(emptyForm);
  useEffect(() => { if (page.data) { setForm(toForm(page.data)); setBase(toForm(page.data)); } }, [page.data]);
  const set = (patch: Partial<Form>) => setForm((f) => ({ ...f, ...patch }));
  const dirty = JSON.stringify(form) !== JSON.stringify(base) || (isNew && form.title !== "");

  const save = useMutation({
    mutationFn: () => isNew ? api<ContentPage>(storePath(id!, "/pages"), { body: form }) : api<ContentPage>(storePath(id!, `/pages/${pageId}`), { method: "PUT", body: form }),
    onSuccess: (p) => {
      toast(t("common.saved"));
      setForm(toForm(p)); setBase(toForm(p));
      qc.invalidateQueries({ queryKey: ["store", id, "pages"] });
      qc.setQueryData(["store", id, "page", p.id], p);
      if (isNew) navigate({ to: "/store/$handle/storefront/pages/$pageId", params: { handle, pageId: p.id }, replace: true, ignoreBlocker: true });
    },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, "/pages/bulk"), { body: { action: "delete", ids: [pageId] } }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "pages"] }); navigate({ to: "/store/$handle/storefront/pages", params: { handle }, ignoreBlocker: true }); },
    onError: (e) => toast(e.message, true),
  });

  if (!isNew && page.isPending) return <Page title="…" narrow><Card><Skeleton lines={6} /></Card></Page>;
  if (!isNew && page.isError) return <Page title={t("pages.title")} narrow><ErrorState error={page.error instanceof ApiError && page.error.status === 404 ? new Error(t("pages.not_found")) : page.error} /></Page>;
  const err = save.error;
  const storefront = summary.data?.storefront_url ?? "";
  const back = <Link to="/store/$handle/storefront/pages" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;
  return (
    <Page sticky title={isNew ? t("pages.add") : base.title} back={back}
      actions={!isNew && base.visible && <a href={`${storefront}/pages/${base.handle}`} target="_blank" rel="noreferrer"><Button>{t("pages.view")}<ExternalLink className="size-3.5 rtl:-scale-x-100" /></Button></a>}>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setForm(base)} />
      {err && <Banner tone="critical">{err instanceof ApiError && err.status === 409 ? t("product.conflict") : err.message}</Banner>}
      <div className="grid gap-4 lg:grid-cols-3">
        <div className="space-y-4 lg:col-span-2">
          <Card>
            <div className="space-y-4">
              <Field label={t("pages.col.title")} error={fieldError(err, "title")}><Input value={form.title} onChange={(e) => set({ title: e.target.value })} /></Field>
              <div className="space-y-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-medium">{t("pages.content")}</span>
                  <GenerateButton feature="page_content" context={{ page_title: form.title, current: form.body_html }}
                    onUse={(f) => set({ body_html: String(f.body_html ?? "") })} />
                </div>
                <Suspense fallback={<div className="min-h-40 rounded-lg border border-stone-300" />}>
                  <RichText label={t("pages.content")} value={form.body_html} onChange={(h) => set({ body_html: h })} />
                </Suspense>
              </div>
            </div>
          </Card>
          <SeoCard title={form.seo_title} description={form.seo_description} handle={form.handle || "…"} fallbackTitle={form.title}
            fallbackDescription={form.body_html} pathPrefix="/pages/" origin={storefront} handleError={fieldError(err, "handle")}
            onChange={(v) => set(v)} />
        </div>
        <div className="space-y-4">
          <VisibilityCard visible={form.visible} publishAt={form.publish_at} publishedAt={page.data?.published_at ?? null}
            unpublishAt={form.unpublish_at} onUnpublish={(v) => set({ unpublish_at: v })} onChange={(v) => set(v)} />
          <TemplateCard type="page" suffix={form.template_suffix} customPage={form.custom_page_name} onChange={(v) => set(v)} />
          {!isNew && <Button variant="critical" className="w-full" onClick={async () => {
            if (await confirmDialog({ title: t("pages.delete_confirm", { count: 1 }), body: t("pages.delete_body"), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate();
          }}>{t("common.delete")}</Button>}
        </div>
      </div>
    </Page>
  );
}
