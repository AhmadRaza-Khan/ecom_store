import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, MessageSquare } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { meQuery, useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import { visibilityOf, type Article, type Blog, type Comment } from "../../lib/content";
import { Badge, Banner, BulkBar, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, SegmentedViews, Select, Skeleton, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { TagsInput } from "../../components/TagsInput";
import { useDebounced } from "../products/ProductList";
import { SeoCard, TemplateCard, useSelection, VisibilityCard } from "./shared";
import { SampleBadge, useSampleIds } from "../../components/SampleData";

const RichText = lazy(() => import("../../components/RichText"));

const useBlogs = () => {
  const { id } = useStore();
  return useQuery({ queryKey: ["store", id, "blogs"], enabled: !!id, queryFn: () => api<{ data: Blog[] }>(storePath(id!, "/blogs")) });
};

// Storefront > Blog.
export function ArticleList() {
  const { t, relative } = useI18n();
  const { id, handle } = useStore();
  const sampleIds = useSampleIds("article");
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const blogs = useBlogs();
  const [blogId, setBlogId] = useState("");
  const [search, setSearch] = useState("");
  const [manage, setManage] = useState(false);
  const q = useDebounced(search);
  const sel = useSelection();
  const list = useQuery({ queryKey: ["store", id, "articles", q, blogId], enabled: !!id,
    queryFn: () => api<{ data: Article[]; total: number }>(storePath(id!, `/articles?limit=250&q=${encodeURIComponent(q)}${blogId ? `&blog_id=${blogId}` : ""}`)) });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, "/articles/bulk"), { body: { action: "delete", ids: [...sel.sel] } }),
    onSuccess: () => { sel.clear(); qc.invalidateQueries({ queryKey: ["store", id, "articles"] }); qc.invalidateQueries({ queryKey: ["store", id, "blogs"] }); },
    onError: (e) => toast(e.message, true),
  });
  const rows = list.data?.data ?? [];
  const actions = (
    <>
      <Link to="/store/$handle/storefront/blog/comments" params={{ handle }}><Button><MessageSquare className="size-4" />{t("blog.comments_link")}</Button></Link>
      <Button onClick={() => setManage(true)}>{t("blog.manage")}</Button>
      <Link to="/store/$handle/storefront/blog/$articleId" params={{ handle, articleId: "new" }}><Button variant="primary">{t("blog.add")}</Button></Link>
    </>
  );
  const manager = manage && <BlogManager onClose={() => setManage(false)} />;
  if (list.isSuccess && rows.length === 0 && !q && !blogId) {
    return <Page title={t("blog.title")} actions={actions}><Card><EmptyState title={t("blog.empty_title")} body={t("blog.empty_body")}
      action={<Link to="/store/$handle/storefront/blog/$articleId" params={{ handle, articleId: "new" }}><Button variant="primary">{t("blog.add")}</Button></Link>} /></Card>{manager}</Page>;
  }
  const allOn = rows.length > 0 && rows.every((a) => sel.has(a.id));
  return (
    <Page title={t("blog.title")} actions={actions}>
      <Card>
        <div className="-m-5">
          <div className="flex flex-wrap gap-2 border-b border-stone-200 p-3">
            <Input type="search" className="min-w-40 flex-1" placeholder={t("common.search")} value={search} onChange={(e) => setSearch(e.target.value)} />
            <Select className="w-auto" value={blogId} onChange={(e) => setBlogId(e.target.value)}>
              <option value="">{t("blog.all_blogs")}</option>
              {blogs.data?.data.map((b) => <option key={b.id} value={b.id}>{b.title}</option>)}
            </Select>
          </div>
          {sel.sel.size > 0 && (
            <BulkBar label={t("pages.selected", { count: sel.sel.size })} onClear={() => sel.clear()}>
              <Button variant="critical" loading={remove.isPending} onClick={async () => {
                if (await confirmDialog({ title: t("blog.delete_many", { count: sel.sel.size }), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate();
              }}>{t("common.delete")}</Button>
            </BulkBar>
          )}
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : (
            <div className="overflow-x-auto"><table className="data-table w-full text-sm">
              <thead className="border-b border-stone-200 text-xs text-stone-500">
                <tr>
                  <th className="w-10 px-4 py-2"><input type="checkbox" aria-label={t("common.select_all")} checked={allOn} onChange={(e) => sel.setAll(rows.map((a) => a.id), e.target.checked)} /></th>
                  <th className="py-2 text-start font-medium">{t("blog.col.title")}</th>
                  <th className="hidden px-4 py-2 text-start font-medium md:table-cell">{t("blog.col.author")}</th>
                  <th className="hidden px-4 py-2 text-start font-medium sm:table-cell">{t("blog.col.blog")}</th>
                  <th className="hidden px-4 py-2 text-start font-medium lg:table-cell">{t("blog.col.updated")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rows.map((a) => {
                  const v = visibilityOf(a);
                  return (
                    <tr key={a.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/storefront/blog/$articleId", params: { handle, articleId: a.id } })}>
                      <td className="px-4 py-3" onClick={(e) => e.stopPropagation()}><input type="checkbox" aria-label={a.title} checked={sel.has(a.id)} onChange={() => sel.toggle(a.id)} /></td>
                      <td className="py-3">
                        <div className="flex items-center gap-2"><span className="font-medium">{a.title}</span><SampleBadge show={sampleIds.has(a.id)} />
                          {v !== "visible" && <Badge tone={v === "scheduled" ? "info" : "neutral"}>{t(`vis.${v}`)}</Badge>}
                          {a.comments_count > 0 && <span className="flex items-center gap-0.5 text-xs text-stone-500"><MessageSquare className="size-3" />{a.comments_count}</span>}</div>
                      </td>
                      <td className="hidden px-4 py-3 text-stone-600 md:table-cell">{a.author}</td>
                      <td className="hidden px-4 py-3 text-stone-600 sm:table-cell">{a.blog_title}</td>
                      <td className="hidden px-4 py-3 text-stone-600 lg:table-cell">{relative(a.updated_at)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table></div>
          )}
        </div>
      </Card>
      {manager}
    </Page>
  );
}

// BlogManager creates, renames and configures blogs (comments policy).
function BlogManager({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const blogs = useBlogs();
  const [editing, setEditing] = useState<Partial<Blog> | null>(null);
  const save = useMutation({
    mutationFn: (b: Partial<Blog>) => {
      const body = { version: b.version ?? 0, title: b.title ?? "", handle: b.handle ?? "", comments: b.comments ?? "disabled",
        template_suffix: b.template_suffix ?? "", seo_title: b.seo_title ?? "", seo_description: b.seo_description ?? "" };
      return b.id ? api<Blog>(storePath(id!, `/blogs/${b.id}`), { method: "PUT", body }) : api<Blog>(storePath(id!, "/blogs"), { body });
    },
    onSuccess: () => { setEditing(null); qc.invalidateQueries({ queryKey: ["store", id, "blogs"] }); qc.invalidateQueries({ queryKey: ["store", id, "articles"] }); toast(t("common.saved")); },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const remove = useMutation({
    mutationFn: (b: Blog) => api(storePath(id!, `/blogs/${b.id}`), { method: "DELETE" }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "blogs"] }); qc.invalidateQueries({ queryKey: ["store", id, "articles"] }); },
    onError: (e) => toast(e.message, true),
  });
  return (
    <Modal open variant="sheet" title={t("blog.manage")} onClose={onClose}
      footer={editing ? <><Button onClick={() => setEditing(null)}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate(editing)}>{t("common.save")}</Button></>
        : <Button variant="primary" onClick={() => setEditing({ title: "", comments: "disabled" })}>{t("blog.new_blog")}</Button>}>
      {editing ? (
        <div className="space-y-3">
          <Field label={t("blog.blog_title")} error={fieldError(save.error, "title")}><Input autoFocus value={editing.title ?? ""} onChange={(e) => setEditing({ ...editing, title: e.target.value })} /></Field>
          {editing.id && <Field label={t("product.seo_handle")} hint={t("pages.handle_hint")} error={fieldError(save.error, "handle")}>
            <Input dir="ltr" value={editing.handle ?? ""} onChange={(e) => setEditing({ ...editing, handle: e.target.value.toLowerCase() })} /></Field>}
          <fieldset className="space-y-1.5 text-sm">
            <legend className="mb-1 font-medium">{t("blog.comments")}</legend>
            {(["disabled", "moderated", "auto_published"] as const).map((c) => (
              <label key={c} className="flex items-center gap-2"><input type="radio" checked={(editing.comments ?? "disabled") === c} onChange={() => setEditing({ ...editing, comments: c })} />{t(`blog.comments.${c}`)}</label>
            ))}
          </fieldset>
        </div>
      ) : (
        <ul className="divide-y divide-line">
          {blogs.data?.data.map((b) => (
            <li key={b.id} className="flex items-center gap-2 py-2 text-sm">
              <div className="min-w-0 flex-1">
                <div className="font-medium">{b.title}</div>
                <div className="text-xs text-stone-500">{t("blog.posts_count", { count: b.articles_count })} · {t(`blog.comments.${b.comments}`)}</div>
              </div>
              <Button variant="plain" onClick={() => setEditing(b)}>{t("common.edit")}</Button>
              <Button variant="plain" aria-label={t("blog.delete_blog")} onClick={async () => {
                if (await confirmDialog({ title: t("blog.delete_blog_confirm", { title: b.title, count: b.articles_count }), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate(b);
              }}>✕</Button>
            </li>
          ))}
        </ul>
      )}
    </Modal>
  );
}

type Form = { blog_id: string; title: string; handle: string; author: string; body_html: string; summary_html: string; image_asset_id: string | null;
  image_alt: string; tags: string[]; template_suffix: string; visible: boolean; publish_at: string | null; unpublish_at: string | null; seo_title: string; seo_description: string; version: number };
const toForm = (a: Article): Form => ({ blog_id: a.blog_id, title: a.title, handle: a.handle, author: a.author, body_html: a.body_html, summary_html: a.summary_html,
  image_asset_id: a.image_asset_id, image_alt: a.image_alt, tags: a.tags, template_suffix: a.template_suffix, visible: a.visible, publish_at: a.publish_at, unpublish_at: a.unpublish_at ?? null,
  seo_title: a.seo_title, seo_description: a.seo_description, version: a.version });

export function ArticleEditor() {
  const { t } = useI18n();
  const { id, handle, summary } = useStore();
  const me = useQuery(meQuery).data;
  const { articleId } = useParams({ strict: false }) as { articleId: string };
  const isNew = articleId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const imageInput = useRef<HTMLInputElement>(null);
  const blogs = useBlogs();
  const art = useQuery({ queryKey: ["store", id, "article", articleId], enabled: !!id && !isNew, queryFn: () => api<Article>(storePath(id!, `/articles/${articleId}`)) });
  const empty = (): Form => ({ blog_id: "", title: "", handle: "", author: me?.name ?? "", body_html: "", summary_html: "", image_asset_id: null, image_alt: "",
    tags: [], template_suffix: "", visible: true, publish_at: null, unpublish_at: null, seo_title: "", seo_description: "", version: 0 });
  const [form, setForm] = useState<Form>(empty);
  const [base, setBase] = useState<Form>(empty);
  const [imagePreview, setImagePreview] = useState<string | undefined>();
  useEffect(() => { if (art.data) { setForm(toForm(art.data)); setBase(toForm(art.data)); setImagePreview(art.data.image_url); } }, [art.data]);
  useEffect(() => {
    // New posts go to the first blog (a "News" blog is created if there's none).
    const first = blogs.data?.data[0]?.id;
    if (isNew && first && !form.blog_id) { setForm((f) => ({ ...f, blog_id: first })); setBase((b) => ({ ...b, blog_id: first })); }
  }, [blogs.data, isNew, form.blog_id]);
  const set = (patch: Partial<Form>) => setForm((f) => ({ ...f, ...patch }));
  const dirty = JSON.stringify(form) !== JSON.stringify(base) || (isNew && form.title !== "");

  const save = useMutation({
    mutationFn: async () => {
      let body = form;
      if (!body.blog_id) { // no blog yet: make the default one
        const b = await api<Blog>(storePath(id!, "/blogs"), { body: { title: "News", comments: "disabled" } });
        body = { ...body, blog_id: b.id };
      }
      return isNew ? api<Article>(storePath(id!, "/articles"), { body }) : api<Article>(storePath(id!, `/articles/${articleId}`), { method: "PUT", body });
    },
    onSuccess: (a) => {
      toast(t("common.saved"));
      setForm(toForm(a)); setBase(toForm(a)); setImagePreview(a.image_url);
      qc.invalidateQueries({ queryKey: ["store", id, "articles"] }); qc.invalidateQueries({ queryKey: ["store", id, "blogs"] });
      qc.setQueryData(["store", id, "article", a.id], a);
      if (isNew) navigate({ to: "/store/$handle/storefront/blog/$articleId", params: { handle, articleId: a.id }, replace: true, ignoreBlocker: true });
    },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, "/articles/bulk"), { body: { action: "delete", ids: [articleId] } }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "articles"] }); navigate({ to: "/store/$handle/storefront/blog", params: { handle }, ignoreBlocker: true }); },
    onError: (e) => toast(e.message, true),
  });
  const uploadImage = async (file?: File) => {
    if (!file) return;
    try {
      const a = await uploadFile(id!, file, "library");
      set({ image_asset_id: a.id });
      setImagePreview(URL.createObjectURL(file));
    } catch (e) { toast((e as Error).message, true); }
  };

  if (!isNew && art.isPending) return <Page title="…"><Card><Skeleton lines={6} /></Card></Page>;
  if (!isNew && art.isError) return <Page title={t("blog.title")}><ErrorState error={art.error} /></Page>;
  const err = save.error;
  const storefront = summary.data?.storefront_url ?? "";
  const blogHandle = blogs.data?.data.find((b) => b.id === form.blog_id)?.handle ?? "news";
  const back = <Link to="/store/$handle/storefront/blog" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;
  return (
    <Page sticky title={isNew ? t("blog.add") : base.title} back={back}
      actions={!isNew && base.visible && art.data && <a href={`${storefront}/blogs/${art.data.blog_handle}/${base.handle}`} target="_blank" rel="noreferrer"><Button>{t("pages.view")}<ExternalLink className="size-3.5 rtl:-scale-x-100" /></Button></a>}>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => { setForm(base); setImagePreview(art.data?.image_url); }} />
      {err && <Banner tone="critical">{err instanceof ApiError && err.status === 409 ? t("product.conflict") : err.message}</Banner>}
      <div className="grid gap-4 lg:grid-cols-3">
        <div className="space-y-4 lg:col-span-2">
          <Card>
            <div className="space-y-4">
              <Field label={t("blog.col.title")} error={fieldError(err, "title")}><Input value={form.title} onChange={(e) => set({ title: e.target.value })} /></Field>
              <div className="space-y-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-medium">{t("pages.content")}</span>
                  <GenerateButton feature="article_draft" context={{ topic: form.title, current: form.body_html }}
                    onUse={(f) => set({ title: String(f.title || form.title), body_html: String(f.body_html ?? ""),
                      summary_html: f.excerpt ? `<p>${escapeHTML(String(f.excerpt))}</p>` : form.summary_html })} />
                </div>
                <Suspense fallback={<div className="min-h-40 rounded-lg border border-stone-300" />}>
                  <RichText label={t("pages.content")} value={form.body_html} onChange={(h) => set({ body_html: h })} />
                </Suspense>
              </div>
            </div>
          </Card>
          <Card title={t("blog.excerpt")}>
            <p className="mb-2 text-sm text-stone-600">{t("blog.excerpt_hint")}</p>
            <Suspense fallback={<div className="min-h-24 rounded-lg border border-stone-300" />}>
              <RichText label={t("blog.excerpt")} value={form.summary_html} onChange={(h) => set({ summary_html: h })} />
            </Suspense>
          </Card>
          <SeoCard title={form.seo_title} description={form.seo_description} handle={form.handle || "…"} fallbackTitle={form.title}
            fallbackDescription={form.summary_html || form.body_html} pathPrefix={`/blogs/${blogHandle}/`} origin={storefront}
            handleError={fieldError(err, "handle")} onChange={(v) => set(v)} />
        </div>
        <div className="space-y-4">
          <VisibilityCard visible={form.visible} publishAt={form.publish_at} publishedAt={art.data?.published_at ?? null}
            unpublishAt={form.unpublish_at} onUnpublish={(v) => set({ unpublish_at: v })} onChange={(v) => set(v)} />
          <Card title={t("blog.image")}>
            <input ref={imageInput} type="file" accept="image/*" hidden onChange={(e) => uploadImage(e.target.files?.[0])} />
            {form.image_asset_id && imagePreview && <img src={imagePreview} alt="" className="mb-2 aspect-video w-full rounded-lg object-cover" />}
            {form.image_asset_id && <Field label={t("blog.image_alt")}><Input value={form.image_alt} onChange={(e) => set({ image_alt: e.target.value })} /></Field>}
            <div className="mt-2 flex gap-2">
              <Button onClick={() => imageInput.current?.click()}>{t("prefs.add_image")}</Button>
              {form.image_asset_id && <Button variant="plain" onClick={() => set({ image_asset_id: null, image_alt: "" })}>{t("common.remove")}</Button>}
            </div>
          </Card>
          <Card title={t("blog.organization")}>
            <div className="space-y-3">
              <Field label={t("blog.author")}><Input value={form.author} onChange={(e) => set({ author: e.target.value })} /></Field>
              <Field label={t("blog.blog")} error={fieldError(err, "blog_id")}>
                <Select value={form.blog_id} onChange={(e) => set({ blog_id: e.target.value })}>
                  {blogs.data?.data.length === 0 && <option value="">News</option>}
                  {blogs.data?.data.map((b) => <option key={b.id} value={b.id}>{b.title}</option>)}
                </Select>
              </Field>
              <Field label={t("blog.tags")}><TagsInput value={form.tags} onChange={(v) => set({ tags: v })} /></Field>
            </div>
          </Card>
          <TemplateCard type="article" suffix={form.template_suffix} onChange={(v) => set({ template_suffix: v.template_suffix })} />
          {!isNew && <Button variant="critical" className="w-full" onClick={async () => {
            if (await confirmDialog({ title: t("blog.delete_confirm", { title: base.title }), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate();
          }}>{t("blog.delete")}</Button>}
        </div>
      </div>
    </Page>
  );
}

// Comments: moderation queue by status (Blog > Comments).
export function CommentList() {
  const { t, relative } = useI18n();
  const { id, handle } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [status, setStatus] = useState<Comment["status"]>("pending");
  const sel = useSelection();
  const list = useQuery({ queryKey: ["store", id, "comments", status], enabled: !!id,
    queryFn: () => api<{ data: Comment[]; total: number }>(storePath(id!, `/comments?status=${status}&limit=250`)) });
  const moderate = useMutation({
    mutationFn: ({ ids, to }: { ids: string[]; to: Comment["status"] }) => api(storePath(id!, "/comments/moderate"), { body: { ids, status: to } }),
    onSuccess: () => { sel.clear(); qc.invalidateQueries({ queryKey: ["store", id, "comments"] }); qc.invalidateQueries({ queryKey: ["store", id, "articles"] }); },
    onError: (e) => toast(e.message, true),
  });
  const rows = list.data?.data ?? [];
  const actionsFor = (s: Comment["status"]): Comment["status"][] =>
    s === "pending" ? ["published", "spam", "removed"] : s === "published" ? ["spam", "removed"] : s === "spam" ? ["pending", "removed"] : ["published"];
  const label = (to: Comment["status"]) => t(to === "published" ? "comments.approve" : to === "spam" ? "comments.mark_spam" : to === "removed" ? "comments.remove" : "comments.not_spam");
  const back = <Link to="/store/$handle/storefront/blog" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;
  return (
    <Page title={t("comments.title")} back={back}>
      <Card>
        <div className="-m-5">
          <div className="border-b border-line p-4">
            <SegmentedViews label={t("comments.title")} value={status} onChange={(s) => { setStatus(s); sel.clear(); }}
              items={(["pending", "published", "spam", "removed"] as const).map((s) => ({ value: s, label: t(`comments.${s}`) }))} />
          </div>
          {sel.sel.size > 0 && (
            <BulkBar label={t("pages.selected", { count: sel.sel.size })} onClear={() => sel.clear()}>
              {actionsFor(status).map((to) => <Button key={to} onClick={() => moderate.mutate({ ids: [...sel.sel], to })}>{label(to)}</Button>)}
            </BulkBar>
          )}
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div>
            : rows.length === 0 ? <p className="p-6 text-center text-sm text-stone-500">{t("comments.empty")}</p> : (
              <ul className="divide-y divide-line">
                {rows.map((c) => (
                  <li key={c.id} className="flex gap-3 px-4 py-3 text-sm">
                    <input type="checkbox" className="mt-1" aria-label={c.author} checked={sel.has(c.id)} onChange={() => sel.toggle(c.id)} />
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-x-2 text-stone-600">
                        <span className="font-medium text-stone-900">{c.author}</span>
                        <a href={`mailto:${c.email}`} className="hover:underline" dir="ltr">{c.email}</a>
                        <span>·</span>
                        <Link to="/store/$handle/storefront/blog/$articleId" params={{ handle, articleId: c.article_id }} className="hover:underline">{t("comments.on", { title: c.article_title })}</Link>
                        <span>· {relative(c.created_at)}</span>
                      </div>
                      <p className="whitespace-pre-line break-words text-stone-900">{c.body}</p>
                      <div className="flex gap-1 pt-1">
                        {actionsFor(c.status).map((to) => <Button key={to} variant={to === "published" ? "primary" : "secondary"} onClick={() => moderate.mutate({ ids: [c.id], to })}>{label(to)}</Button>)}
                      </div>
                    </div>
                  </li>
                ))}
              </ul>
            )}
        </div>
      </Card>
    </Page>
  );
}

const escapeHTML = (s: string) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
