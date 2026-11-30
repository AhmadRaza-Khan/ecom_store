// The email builder (specs 27 §3) shared by campaigns and automation
// emails: blocks on the left, the real rendered email on the right (as a
// customer gets it, desktop or phone width), merge tags, test sends.
import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import {
  ArrowDown, ArrowUp, Columns2, Heading, Image as ImageIcon, LayoutTemplate, Minus, MonitorSmartphone, MousePointerClick, Send,
  Share2, ShoppingBag, Smartphone, Space, TicketPercent, Trash2, Type, Upload,
} from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { meQuery, useStore } from "../../lib/store";
import { BLOCK_TYPES, cleanContent, MERGE_TAGS, SOCIAL, type Block, type BlockType, type Content } from "../../lib/marketing";
import { thumbOf, uploadFile, type Asset } from "../../lib/upload";
import { Banner, Button, Card, cx, Field, fieldError, Input, Modal, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { ResourcePicker } from "../discounts/Pickers";
import { useDebounced } from "../products/ProductList";
import type { Key } from "../../locales/en";

const blockIcons: Record<BlockType, typeof Type> = {
  header: LayoutTemplate, heading: Heading, text: Type, image: ImageIcon, button: MousePointerClick, products: ShoppingBag,
  discount: TicketPercent, divider: Minus, social: Share2, spacer: Space,
};

export function newBlock(type: BlockType, t: (k: Key) => string): Block {
  switch (type) {
    case "heading": return { type, text: t("mkt.block.heading_default") };
    case "text": return { type, text: t("mkt.block.text_default") };
    case "button": return { type, text: t("mkt.block.button_default"), url: "/collections/all", align: "center" };
    case "products": return { type, product_ids: [], columns: 2, _products: [] };
    case "discount": return { type, code: "", text: "" };
    case "social": return { type, links: {} };
    default: return { type };
  }
}

export type EmailValue = { subject: string; preheader: string; content: Content; locale: string };

export function EmailEditor({ value, onChange, disabled, errors, prefix = "" }: {
  value: EmailValue; onChange: (v: EmailValue) => void; disabled?: boolean; errors?: unknown; prefix?: string;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState<number | null>(value.content.blocks.length ? null : -1);
  const [testing, setTesting] = useState(false);
  const blocks = value.content.blocks;
  const set = (b: Block[]) => onChange({ ...value, content: { ...value.content, blocks: b } });
  const update = (i: number, b: Block) => set(blocks.map((x, k) => (k === i ? b : x)));
  const move = (i: number, d: -1 | 1) => {
    const j = i + d;
    if (j < 0 || j >= blocks.length) return;
    const next = [...blocks];
    [next[i], next[j]] = [next[j], next[i]];
    set(next);
    setOpen(j);
  };
  return (
    <div className="grid gap-5 xl:grid-cols-[minmax(0,1fr)_minmax(0,1.1fr)]">
      <div className="space-y-5">
        <Card>
          <div className="space-y-4">
            {!disabled && <div className="-mb-2 flex justify-end"><GenerateButton feature="campaign_copy" locale={value.locale}
              context={{ subject: value.subject, current_text: blocks.filter((b) => b.type === "heading" || b.type === "text").map((b) => b.text).join("\n") }}
              onUse={(f) => onChange({ ...value, subject: String(f.subject ?? value.subject), preheader: String(f.preheader ?? value.preheader),
                content: { ...value.content, blocks: withCopy(blocks, String(f.heading ?? ""), String(f.body ?? ""), String(f.button ?? "")) } })} /></div>}
            <Field label={t("mkt.subject")} error={fieldError(errors, prefix + "subject")} hint={t("mkt.merge_hint", { tags: MERGE_TAGS.map((m) => `{{${m}}}`).join(" ") })}>
              <Input value={value.subject} maxLength={200} disabled={disabled} onChange={(e) => onChange({ ...value, subject: e.target.value })} />
            </Field>
            <Field label={t("mkt.preheader")} optional hint={t("mkt.preheader_hint")} error={fieldError(errors, prefix + "preheader")}>
              <Input value={value.preheader} maxLength={200} disabled={disabled} onChange={(e) => onChange({ ...value, preheader: e.target.value })} />
            </Field>
            <div className="grid grid-cols-2 gap-3">
              <Field label={t("mkt.accent")} optional>
                <div className="flex items-center gap-2">
                  <input type="color" className="h-9 w-12 rounded border border-line" disabled={disabled} value={value.content.style?.accent || "#111827"}
                    onChange={(e) => onChange({ ...value, content: { ...value.content, style: { ...value.content.style, accent: e.target.value } } })} />
                  {value.content.style?.accent && !disabled && <button type="button" className="text-xs text-brand hover:underline"
                    onClick={() => onChange({ ...value, content: { ...value.content, style: { ...value.content.style, accent: undefined } } })}>{t("mkt.use_brand")}</button>}
                </div>
              </Field>
              <Field label={t("mkt.background")} optional>
                <input type="color" className="h-9 w-12 rounded border border-line" disabled={disabled} value={value.content.style?.background || "#f5f5f4"}
                  onChange={(e) => onChange({ ...value, content: { ...value.content, style: { ...value.content.style, background: e.target.value } } })} />
              </Field>
            </div>
          </div>
        </Card>
        <Card title={t("mkt.content")} actions={!disabled && <Button size="sm" onClick={() => setTesting(true)}><Send className="size-3.5" />{t("mkt.send_test")}</Button>}>
          {fieldError(errors, prefix + "content") && <Banner tone="critical">{fieldError(errors, prefix + "content")}</Banner>}
          <ol className="space-y-2">
            {blocks.map((b, i) => {
              const Icon = blockIcons[b.type];
              const err = Object.keys(errorFields(errors)).find((f) => f.startsWith(`${prefix}content.blocks.${i}.`));
              return (
                <li key={i} className={cx("rounded-lg border", open === i ? "border-brand" : err ? "border-danger" : "border-line")}>
                  <div className="flex items-center gap-2 px-3 py-2">
                    <button type="button" className="flex min-w-0 flex-1 items-center gap-2 text-start text-sm" onClick={() => setOpen(open === i ? null : i)}>
                      <Icon className="size-4 shrink-0 text-ink-muted" />
                      <span className="font-medium">{t(`mkt.block.${b.type}` as Key)}</span>
                      <span className="truncate text-ink-muted">{summary(b)}</span>
                    </button>
                    {!disabled && <>
                      <button type="button" aria-label={t("mkt.move_up")} className="rounded p-1 hover:bg-muted disabled:opacity-30" disabled={i === 0} onClick={() => move(i, -1)}><ArrowUp className="size-4" /></button>
                      <button type="button" aria-label={t("mkt.move_down")} className="rounded p-1 hover:bg-muted disabled:opacity-30" disabled={i === blocks.length - 1} onClick={() => move(i, 1)}><ArrowDown className="size-4" /></button>
                      <button type="button" aria-label={t("common.delete")} className="rounded p-1 text-danger hover:bg-muted" onClick={() => { set(blocks.filter((_, k) => k !== i)); setOpen(null); }}><Trash2 className="size-4" /></button>
                    </>}
                  </div>
                  {open === i && <div className="border-t border-line p-3"><BlockForm block={b} disabled={disabled} onChange={(x) => update(i, x)} /></div>}
                  {err && open !== i && <p className="px-3 pb-2 text-xs text-danger">{errorFields(errors)[err]}</p>}
                </li>
              );
            })}
          </ol>
          {!disabled && (
            <div className="mt-3">
              <div className="mb-2 text-xs font-medium text-ink-muted">{t("mkt.add_block")}</div>
              <div className="flex flex-wrap gap-1.5">
                {BLOCK_TYPES.map((bt) => {
                  const Icon = blockIcons[bt];
                  return <Button key={bt} size="sm" onClick={() => { set([...blocks, newBlock(bt, t)]); setOpen(blocks.length); }}><Icon className="size-3.5" />{t(`mkt.block.${bt}` as Key)}</Button>;
                })}
              </div>
            </div>
          )}
        </Card>
      </div>
      <Preview value={value} />
      {testing && <TestModal value={value} onClose={() => setTesting(false)} />}
    </div>
  );
}

function errorFields(err: unknown): Record<string, string> {
  if (!(err instanceof ApiError)) return {};
  return Object.fromEntries(err.errors.map((e) => [e.field, e.message ?? e.code]));
}

function summary(b: Block) {
  switch (b.type) {
    case "heading": case "text": case "button": return b.text?.slice(0, 60) ?? "";
    case "products": return (b._products ?? []).map((p) => p.title).join(", ") || (b.product_ids?.length ? `${b.product_ids.length}` : "");
    case "discount": return b.code ?? "";
    case "image": return b.alt ?? "";
    default: return "";
  }
}

function BlockForm({ block: b, onChange, disabled }: { block: Block; onChange: (b: Block) => void; disabled?: boolean }) {
  const { t } = useI18n();
  const align = (
    <Field label={t("mkt.align")}>
      <Select value={b.align ?? "start"} disabled={disabled} onChange={(e) => onChange({ ...b, align: e.target.value as Block["align"] })}>
        <option value="start">{t("mkt.align.start")}</option><option value="center">{t("mkt.align.center")}</option>
      </Select>
    </Field>
  );
  switch (b.type) {
    case "header":
      return <p className="text-[13px] text-ink-muted">{t("mkt.block.header_hint")}</p>;
    case "heading":
      return <div className="space-y-3"><Field label={t("mkt.text")}><Input value={b.text ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, text: e.target.value })} /></Field>{align}</div>;
    case "text":
      return <div className="space-y-3"><Field label={t("mkt.text")} hint={t("mkt.text_hint")}><Textarea rows={6} value={b.text ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, text: e.target.value })} /></Field>{align}</div>;
    case "button":
      return (
        <div className="space-y-3">
          <Field label={t("mkt.button_label")}><Input value={b.text ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, text: e.target.value })} /></Field>
          <Field label={t("mkt.link")} hint={t("mkt.link_hint")}><Input dir="ltr" value={b.url ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, url: e.target.value })} /></Field>
          {align}
        </div>
      );
    case "image":
      return (
        <div className="space-y-3">
          <ImageField block={b} disabled={disabled} onChange={onChange} />
          <Field label={t("mkt.alt")} hint={t("mkt.alt_hint")}><Input value={b.alt ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, alt: e.target.value })} /></Field>
          <Field label={t("mkt.link")} optional><Input dir="ltr" value={b.url ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, url: e.target.value })} /></Field>
        </div>
      );
    case "products":
      return (
        <div className="space-y-3">
          <ResourcePicker kind="product" disabled={disabled} value={b._products ?? (b.product_ids ?? []).map((id) => ({ id, title: id.slice(0, 8) }))}
            onChange={(v) => onChange({ ...b, product_ids: v.slice(0, 12).map((x) => x.id), _products: v.slice(0, 12) })} />
          <Field label={t("mkt.columns")}>
            <Select value={String(b.columns ?? 2)} disabled={disabled} onChange={(e) => onChange({ ...b, columns: Number(e.target.value) })}>
              {[1, 2, 3].map((n) => <option key={n} value={n}>{n}</option>)}
            </Select>
          </Field>
          <p className="text-[13px] text-ink-muted">{t("mkt.products_hint")}</p>
        </div>
      );
    case "discount":
      return (
        <div className="space-y-3">
          <Field label={t("mkt.code")} hint={t("mkt.code_hint")}><Input dir="ltr" value={b.code ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, code: e.target.value })} /></Field>
          <Field label={t("mkt.text")} optional><Input value={b.text ?? ""} disabled={disabled} onChange={(e) => onChange({ ...b, text: e.target.value })} /></Field>
        </div>
      );
    case "social":
      return (
        <div className="grid gap-3 sm:grid-cols-2">
          {SOCIAL.map((n) => (
            <Field key={n} label={t(`mkt.social.${n}` as Key)} optional>
              <Input dir="ltr" placeholder="https://" value={b.links?.[n] ?? ""} disabled={disabled}
                onChange={(e) => { const links = { ...(b.links ?? {}) }; if (e.target.value) links[n] = e.target.value; else delete links[n]; onChange({ ...b, links }); }} />
            </Field>
          ))}
        </div>
      );
    default:
      return <p className="text-[13px] text-ink-muted">{t("mkt.block.no_options")}</p>;
  }
}

function ImageField({ block: b, onChange, disabled }: { block: Block; onChange: (b: Block) => void; disabled?: boolean }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const [choosing, setChoosing] = useState(false);
  const [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const asset = useQuery({ queryKey: ["store", id, "file", b.asset_id], enabled: !!id && !!b.asset_id && !b._thumb, staleTime: 60_000,
    queryFn: () => api<Asset>(storePath(id!, `/files/${b.asset_id}`)) });
  const src = b._thumb ?? (asset.data ? thumbOf(asset.data) : b.image);
  const pick = (a: Asset) => onChange({ ...b, asset_id: a.id, image: undefined, _thumb: thumbOf(a), alt: b.alt || a.alt });
  return (
    <div className="flex items-center gap-3">
      <div className="flex size-20 shrink-0 items-center justify-center overflow-hidden rounded-lg bg-muted ring-1 ring-line">
        {src ? <img src={src} alt="" className="size-full object-cover" /> : <ImageIcon className="size-6 text-ink-subtle" />}
      </div>
      {!disabled && <div className="flex flex-wrap gap-2">
        <Button size="sm" onClick={() => setChoosing(true)}>{t("mkt.choose_image")}</Button>
        <Button size="sm" loading={busy} onClick={() => input.current?.click()}><Upload className="size-3.5" />{t("mkt.upload")}</Button>
        <input ref={input} type="file" accept="image/png,image/jpeg,image/gif" className="hidden" onChange={async (e) => {
          const f = e.target.files?.[0];
          if (!f || !id) return;
          setBusy(true);
          try { pick(await uploadFile(id, f, "library")); } catch (err) { toast((err as Error).message, true); } finally { setBusy(false); }
        }} />
      </div>}
      {choosing && <FileChooser onClose={() => setChoosing(false)} onPick={(a) => { pick(a); setChoosing(false); }} />}
    </div>
  );
}

function FileChooser({ onClose, onPick }: { onClose: () => void; onPick: (a: Asset) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [q, setQ] = useState("");
  const dq = useDebounced(q);
  const files = useQuery({ queryKey: ["store", id, "files", "images", dq], enabled: !!id,
    queryFn: () => api<{ data: Asset[] }>(storePath(id!, `/files?kind=image&q=${encodeURIComponent(dq)}`)).then((r) => r.data) });
  return (
    <Modal open title={t("mkt.choose_image")} onClose={onClose} footer={<Button onClick={onClose}>{t("common.cancel")}</Button>}>
      <Input type="search" placeholder={t("mkt.search_files")} value={q} onChange={(e) => setQ(e.target.value)} className="mb-3" />
      {!files.data ? <Skeleton lines={4} /> : files.data.length === 0 ? <p className="text-sm text-ink-muted">{t("mkt.no_files")}</p> : (
        <div className="grid max-h-96 grid-cols-3 gap-2 overflow-y-auto sm:grid-cols-4">
          {files.data.filter((a) => a.status === "ready").map((a) => (
            <button key={a.id} type="button" className="aspect-square overflow-hidden rounded-lg ring-1 ring-line hover:ring-2 hover:ring-brand" onClick={() => onPick(a)} title={a.filename}>
              <img src={thumbOf(a)} alt={a.alt} className="size-full object-cover" />
            </button>
          ))}
        </div>
      )}
    </Modal>
  );
}

function Preview({ value }: { value: EmailValue }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [mobile, setMobile] = useState(false);
  const body = useMemo(() => JSON.stringify({ subject: value.subject, preheader: value.preheader, locale: value.locale, content: cleanContent(value.content) }), [value]);
  const debounced = useDebounced(body, 600);
  const q = useQuery({ queryKey: ["store", id, "email-preview", debounced], enabled: !!id, placeholderData: (p) => p, retry: false,
    queryFn: () => api<{ html: string }>(storePath(id!, "/marketing/email-preview"), { method: "POST", body: JSON.parse(debounced) }) });
  return (
    <div className="xl:sticky xl:top-20 xl:self-start">
      <Card title={t("mkt.preview")} actions={
        <div className="flex rounded-lg border border-line p-0.5">
          <button type="button" aria-label={t("mkt.desktop")} className={cx("rounded-md p-1.5", !mobile && "bg-muted")} onClick={() => setMobile(false)}><MonitorSmartphone className="size-4" /></button>
          <button type="button" aria-label={t("mkt.mobile")} className={cx("rounded-md p-1.5", mobile && "bg-muted")} onClick={() => setMobile(true)}><Smartphone className="size-4" /></button>
        </div>}>
        <div className="-mx-5 -mb-5 border-t border-line bg-muted/60 p-3">
          <div className="mb-2 rounded-md bg-white px-3 py-2 text-xs ring-1 ring-line">
            <div className="font-semibold text-ink">{value.subject || t("mkt.no_subject")}</div>
            {value.preheader && <div className="truncate text-ink-muted">{value.preheader}</div>}
          </div>
          {q.isError && !q.data ? <Banner tone="critical">{(q.error as Error).message}</Banner> : (
            <iframe title={t("mkt.preview")} sandbox="" srcDoc={q.data?.html ?? ""}
              className={cx("mx-auto block h-[640px] rounded-md bg-white ring-1 ring-line transition-[width]", mobile ? "w-[375px]" : "w-full")} />
          )}
        </div>
      </Card>
    </div>
  );
}

function TestModal({ value, onClose }: { value: EmailValue; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const me = useQuery(meQuery);
  const toast = useToast();
  const [to, setTo] = useState("");
  useEffect(() => { if (me.data?.email) setTo((cur) => cur || me.data.email); }, [me.data]);
  const send = useMutation({
    mutationFn: () => api(storePath(id!, "/marketing/email-test"), { method: "POST", body: {
      subject: value.subject, preheader: value.preheader, locale: value.locale, content: cleanContent(value.content),
      to: to.split(/[,\s]+/).filter(Boolean) } }),
    onSuccess: () => { toast(t("mkt.test_sent")); onClose(); },
  });
  return (
    <Modal open title={t("mkt.send_test")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={send.isPending} onClick={() => send.mutate()}><Send className="size-4" />{t("mkt.send")}</Button></>}>
      {send.error && !(send.error instanceof ApiError && send.error.errors.length) && <Banner tone="critical">{send.error.message}</Banner>}
      <Field label={t("mkt.test_to")} hint={t("mkt.test_to_hint")} error={fieldError(send.error, "to")}>
        <Input dir="ltr" value={to} onChange={(e) => setTo(e.target.value)} />
      </Field>
      <p className="mt-3 flex items-center gap-1.5 text-[13px] text-ink-muted"><Columns2 className="size-3.5" />{t("mkt.test_note")}</p>
    </Modal>
  );
}

// withCopy puts generated copy into the first heading, text and button
// blocks, adding the ones that are missing.
function withCopy(blocks: Block[], heading: string, body: string, button: string): Block[] {
  const next = [...blocks];
  const put = (type: Block["type"], text: string) => {
    if (!text) return;
    const i = next.findIndex((b) => b.type === type);
    if (i >= 0) next[i] = { ...next[i], text };
    else next.push({ type, text, ...(type === "button" ? { url: "" } : {}) });
  };
  put("heading", heading);
  put("text", body);
  put("button", button);
  return next;
}
