// The admin assistant (specs-v2/54): ask how to do something, ask about the
// store's numbers, or ask for a change, which it proposes and you confirm.
// Confirming calls the normal admin API as you; the assistant never writes.
import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { BookOpen, Check, History, MessageSquarePlus, Send, Sparkles, Trash2, X } from "lucide-react";
import { aiApi, useAIStatus, type AssistantAction, type AssistantConversation, type AssistantMessage } from "../lib/ai";
import { api, storePath } from "../lib/api";
import { useI18n } from "../lib/i18n";
import { useStore } from "../lib/store";
import { useHelp } from "./HelpDrawer";
import { Banner, Button, Modal, Spinner, cx, useToast } from "./ui";
import type { Key } from "../locales/en";

export function AssistantButton() {
  const { t } = useI18n();
  const { id } = useStore();
  const st = useAIStatus(id);
  const [open, setOpen] = useState(false);
  if (!st?.enabled) return null;
  return (
    <>
      <button type="button" onClick={() => setOpen(true)} title={t("assist.open")} aria-label={t("assist.open")}
        className="flex h-9 items-center gap-1.5 rounded-md px-2 text-sm font-medium text-brand hover:bg-brand-tint">
        <Sparkles className="size-4" /><span className="hidden md:inline">{t("assist.button")}</span>
      </button>
      {open && <AssistantPanel onClose={() => setOpen(false)} />}
    </>
  );
}

function AssistantPanel({ onClose }: { onClose: () => void }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const loc = useLocation();
  const [convId, setConvId] = useState<string | null>(null);
  const [text, setText] = useState("");
  const [history, setHistory] = useState(false);
  const end = useRef<HTMLDivElement>(null);
  const conv = useQuery({ queryKey: ["store", id, "assistant", convId], enabled: !!id && !!convId,
    queryFn: () => aiApi(id!).assistantConversation(convId!) });
  const ask = useMutation({
    mutationFn: (q: string) => aiApi(id!).ask({ conversation_id: convId ?? undefined, text: q, page: loc.pathname.replace(/^\/store\/[^/]+/, ""), locale }),
    onSuccess: (c) => {
      setConvId(c.id);
      qc.setQueryData(["store", id, "assistant", c.id], c);
      void qc.invalidateQueries({ queryKey: ["store", id, "assistant-list"] });
      void qc.invalidateQueries({ queryKey: ["ai", id, "status"] });
    },
  });
  const pending = ask.isPending ? ask.variables : null;
  const msgs: AssistantMessage[] = conv.data?.messages ?? [];
  useEffect(() => { end.current?.scrollIntoView({ block: "end" }); }, [msgs.length, pending]);
  const send = () => {
    const q = text.trim();
    if (!q || ask.isPending) return;
    setText("");
    ask.mutate(q);
  };
  return (
    <Modal open variant="sheet" title={<span className="flex items-center gap-2"><Sparkles className="size-4 text-brand" />{t("assist.title")}</span>} onClose={onClose}>
      <div className="-mt-2 flex items-center justify-end gap-1">
        <Button size="sm" variant="plain" onClick={() => setHistory(!history)}><History className="size-4" />{t("assist.history")}</Button>
        <Button size="sm" variant="plain" onClick={() => { setConvId(null); setHistory(false); ask.reset(); }}><MessageSquarePlus className="size-4" />{t("assist.new")}</Button>
      </div>
      {history ? <Conversations onPick={(c) => { setConvId(c); setHistory(false); }} current={convId} onDeleted={(c) => c === convId && setConvId(null)} /> : (
        <div className="flex min-h-[50vh] flex-col">
          <div className="flex-1 space-y-3">
            {msgs.length === 0 && !pending && <Intro onPick={(q) => ask.mutate(q)} />}
            {msgs.map((m) => <Bubble key={m.seq} m={m} convId={convId!} />)}
            {pending && <>
              <div className="ms-auto max-w-[85%] whitespace-pre-wrap rounded-2xl rounded-ee-sm bg-brand px-3 py-2 text-sm text-white" dir="auto">{pending}</div>
              <div className="flex items-center gap-2 text-sm text-ink-muted"><Spinner className="size-4" />{t("assist.thinking")}</div>
            </>}
            {ask.error && <Banner tone="critical">{ask.error.message}</Banner>}
            <div ref={end} />
          </div>
          <div className="sticky bottom-0 mt-4 flex items-end gap-2 border-t border-line bg-white pt-3">
            <textarea value={text} rows={2} maxLength={2000} dir="auto" placeholder={t("assist.placeholder")} aria-label={t("assist.placeholder")}
              onChange={(e) => setText(e.target.value)} onKeyDown={(e) => { if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); send(); } }}
              className="min-h-11 flex-1 resize-none rounded-[10px] border border-line-strong px-3 py-2 text-sm focus:border-brand focus:outline-none" />
            <Button variant="primary" aria-label={t("assist.send")} disabled={!text.trim() || ask.isPending} onClick={send}><Send className="size-4 rtl:-scale-x-100" /></Button>
          </div>
          <p className="mt-2 text-xs text-ink-muted">{t("assist.disclaimer")}</p>
        </div>
      )}
    </Modal>
  );
}

function Intro({ onPick }: { onPick: (q: string) => void }) {
  const { t } = useI18n();
  const examples = [t("assist.ex.howto"), t("assist.ex.sales"), t("assist.ex.discount")];
  return (
    <div className="space-y-3 py-4">
      <p className="text-sm text-ink-muted">{t("assist.intro")}</p>
      <div className="space-y-2">
        {examples.map((q) => (
          <button key={q} type="button" onClick={() => onPick(q)} className="block w-full rounded-lg border border-line px-3 py-2 text-start text-sm hover:border-brand hover:bg-brand-tint/40">{q}</button>
        ))}
      </div>
    </div>
  );
}

function Bubble({ m, convId }: { m: AssistantMessage; convId: string }) {
  const { t } = useI18n();
  const help = useHelp();
  if (m.role === "user") {
    return <div className="ms-auto max-w-[85%] whitespace-pre-wrap rounded-2xl rounded-ee-sm bg-brand px-3 py-2 text-sm text-white" dir="auto">{m.text}</div>;
  }
  return (
    <div className="max-w-[95%] space-y-2">
      {m.text && <div className="whitespace-pre-wrap rounded-2xl rounded-es-sm bg-muted px-3 py-2 text-sm text-ink" dir="auto">{m.text}</div>}
      {(m.actions ?? []).map((a) => <ActionCard key={a.id} a={a} convId={convId} />)}
      {(m.sources ?? []).length > 0 && (
        <div className="flex flex-wrap gap-1.5">
          {m.sources!.map((s) => (
            <button key={s.slug} type="button" onClick={() => help.open(s.slug)}
              className="inline-flex items-center gap-1 rounded-full border border-line px-2.5 py-1 text-xs text-ink-muted hover:border-brand hover:text-brand">
              <BookOpen className="size-3" />{s.title || t("assist.article")}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

function ActionCard({ a, convId }: { a: AssistantAction; convId: string }) {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const settle = async (status: "done" | "dismissed", link = "") => {
    await aiApi(id!).markAction(convId, a.id, status, link);
    await qc.invalidateQueries({ queryKey: ["store", id, "assistant", convId] });
  };
  const run = useMutation({
    mutationFn: async () => {
      const out = await api<{ id?: string }>(storePath(id!, a.request.path), { method: a.request.method, body: a.request.body });
      const link = a.kind === "create_discount" && out?.id ? `/discounts/${out.id}` : a.kind.startsWith("product") ? "/products" : "";
      await settle("done", link);
      return link;
    },
    onSuccess: () => { toast(t("assist.done")); void qc.invalidateQueries({ queryKey: ["store", id] }); },
  });
  const allowed = can(a.permission);
  return (
    <div className={cx("rounded-xl border p-3", a.status === "proposed" ? "border-brand/40 bg-brand-tint/30" : "border-line bg-white")}>
      <div className="flex items-center gap-2 text-sm font-medium">
        {a.status === "done" ? <Check className="size-4 text-success" /> : a.status === "dismissed" ? <X className="size-4 text-ink-muted" /> : <Sparkles className="size-4 text-brand" />}
        {a.summary}
        <span className="ms-auto text-xs font-normal text-ink-muted">{t(`assist.status.${a.status}` as Key)}</span>
      </div>
      <ul className="mt-1.5 space-y-0.5 text-[13px] text-ink-muted" dir="auto">{a.details.map((d) => <li key={d}>{d}</li>)}</ul>
      {run.error && <Banner tone="critical">{run.error.message}</Banner>}
      {a.status === "proposed" && (
        <div className="mt-2 flex flex-wrap gap-2">
          <Button size="sm" variant="primary" disabled={!allowed} loading={run.isPending} onClick={() => run.mutate()}>{t("assist.confirm")}</Button>
          <Button size="sm" disabled={run.isPending} onClick={() => void settle("dismissed")}>{t("assist.dismiss")}</Button>
          {!allowed && <span className="self-center text-xs text-ink-muted">{t("assist.no_permission")}</span>}
        </div>
      )}
      {a.status === "done" && a.result?.link && (
        <button type="button" className="mt-2 text-xs font-medium text-brand hover:underline"
          onClick={() => navigate({ to: `/store/$handle${a.result!.link}` as never, params: { handle } as never })}>{t("assist.open_result")}</button>
      )}
    </div>
  );
}

function Conversations({ onPick, current, onDeleted }: { onPick: (id: string) => void; current: string | null; onDeleted: (id: string) => void }) {
  const { t, relative } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const list = useQuery({ queryKey: ["store", id, "assistant-list"], enabled: !!id, queryFn: () => aiApi(id!).conversations() });
  const del = useMutation({
    mutationFn: (c: string) => aiApi(id!).deleteConversation(c),
    onSuccess: (_, c) => { onDeleted(c); void qc.invalidateQueries({ queryKey: ["store", id, "assistant-list"] }); },
  });
  if (!list.data) return <Spinner />;
  if (list.data.length === 0) return <p className="py-6 text-center text-sm text-ink-muted">{t("assist.no_history")}</p>;
  return (
    <ul className="divide-y divide-line">
      {list.data.map((c: AssistantConversation) => (
        <li key={c.id} className={cx("flex items-center gap-2 py-2", c.id === current && "font-medium")}>
          <button type="button" className="min-w-0 flex-1 truncate text-start text-sm hover:text-brand" dir="auto" onClick={() => onPick(c.id)}>{c.title || "…"}</button>
          <span className="text-xs text-ink-muted">{relative(c.updated_at)}</span>
          <button type="button" aria-label={t("common.delete")} className="rounded p-1 text-danger hover:bg-muted" onClick={() => del.mutate(c.id)}><Trash2 className="size-4" /></button>
        </li>
      ))}
      <li className="pt-3 text-xs text-ink-muted">{t("assist.kept")}</li>
    </ul>
  );
}
