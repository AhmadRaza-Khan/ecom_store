// Inbox settings: quick replies (any agent) and the away message with
// business hours (settings.notifications).
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Button, Field, fieldError, Input, Modal, Switch, Textarea, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

type QuickReply = { id: string; shortcut: string; body: string };
type Settings = { away_enabled: boolean; away_message: string; business_hours: Record<string, [string, string]>; version: number };

const days = ["sat", "sun", "mon", "tue", "wed", "thu", "fri"] as const;

export function InboxSettings({ storeId, quick, onClose }: { storeId: string; quick: QuickReply[]; onClose: () => void }) {
  const { t } = useI18n();
  const { can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [shortcut, setShortcut] = useState("");
  const [body, setBody] = useState("");
  const settings = useQuery({ queryKey: ["store", storeId, "inbox", "settings"], queryFn: () => api<Settings>(storePath(storeId, "/inbox/settings")) });
  const [draft, setDraft] = useState<Settings | null>(null);
  useEffect(() => { if (settings.data && !draft) setDraft(settings.data); }, [settings.data, draft]);

  const refreshQuick = () => qc.invalidateQueries({ queryKey: ["store", storeId, "inbox", "quick"] });
  const add = useMutation({
    mutationFn: () => api<QuickReply>(storePath(storeId, "/inbox/quick-replies"), { body: { shortcut, body } }),
    onSuccess: () => { setShortcut(""); setBody(""); void refreshQuick(); },
  });
  const remove = useMutation({
    mutationFn: (id: string) => api(storePath(storeId, `/inbox/quick-replies/${id}`), { method: "DELETE" }),
    onSuccess: () => void refreshQuick(),
    onError: (e) => toast((e as Error).message, true),
  });
  const save = useMutation({
    mutationFn: (s: Settings) => api<Settings>(storePath(storeId, "/inbox/settings"), { method: "PUT", body: s }),
    onSuccess: (s) => { setDraft(s); qc.setQueryData(["store", storeId, "inbox", "settings"], s); toast(t("common.saved")); },
    onError: (e) => toast((e as Error).message, true),
  });
  const canSettings = can("settings.notifications");
  const setDay = (d: string, v: [string, string] | null) => setDraft((s) => {
    if (!s) return s;
    const h = { ...s.business_hours };
    if (v) h[d] = v; else delete h[d];
    return { ...s, business_hours: h };
  });

  return (
    <Modal open title={t("inbox.settings")} onClose={onClose} size="md">
      <div className="space-y-8">
        <section className="space-y-3">
          <div>
            <h3 className="font-medium text-ink">{t("inbox.quick_replies")}</h3>
            <p className="text-sm text-ink-muted">{t("inbox.quick_replies_hint")}</p>
          </div>
          {quick.length === 0 ? <p className="text-sm text-ink-muted">{t("inbox.no_quick_replies")}</p> : (
            <ul className="divide-y divide-line rounded-lg border border-line">
              {quick.map((q) => (
                <li key={q.id} className="flex items-start gap-3 p-3 text-sm">
                  <span className="font-mono text-brand">/{q.shortcut}</span>
                  <span className="min-w-0 flex-1 whitespace-pre-wrap text-ink-muted" dir="auto">{q.body}</span>
                  {can("inbox.reply") && (
                    <button type="button" onClick={() => remove.mutate(q.id)} className="text-ink-faint hover:text-danger" aria-label={t("common.delete" as Key)}><Trash2 className="size-4" /></button>
                  )}
                </li>
              ))}
            </ul>
          )}
          {can("inbox.reply") && (
            <div className="grid gap-2 sm:grid-cols-[10rem_1fr_auto] sm:items-end">
              <Field label={t("inbox.shortcut")} error={fieldError(add.error, "shortcut")}>
                <Input value={shortcut} onChange={(e) => setShortcut(e.target.value)} placeholder="delivery" dir="ltr" />
              </Field>
              <Field label={t("inbox.reply_text")} error={fieldError(add.error, "body")}>
                <Textarea rows={1} value={body} onChange={(e) => setBody(e.target.value)} dir="auto" maxLength={1024} />
              </Field>
              <Button onClick={() => add.mutate()} loading={add.isPending} disabled={!shortcut.trim() || !body.trim()}>{t("inbox.add_quick_reply")}</Button>
            </div>
          )}
          {add.error && !fieldError(add.error, "shortcut") && !fieldError(add.error, "body") && <p className="text-sm text-danger">{(add.error as Error).message}</p>}
        </section>

        {draft && (
          <section className="space-y-4">
            <div>
              <h3 className="font-medium text-ink">{t("inbox.away")}</h3>
              <p className="text-sm text-ink-muted">{t("inbox.away_hint")}</p>
            </div>
            <Switch checked={draft.away_enabled} disabled={!canSettings} label={t("inbox.away_enabled")} onChange={(v) => setDraft({ ...draft, away_enabled: v })} />
            <Field label={t("inbox.away")} error={fieldError(save.error, "away_message")}>
              <Textarea rows={3} value={draft.away_message} disabled={!canSettings} dir="auto" maxLength={1024}
                onChange={(e) => setDraft({ ...draft, away_message: e.target.value })} />
            </Field>
            <div>
              <h4 className="text-sm font-medium text-ink">{t("inbox.hours")}</h4>
              <p className="mb-2 text-xs text-ink-muted">{t("inbox.hours_hint")}</p>
              <div className="space-y-1.5">
                {days.map((d) => {
                  const h = draft.business_hours[d];
                  return (
                    <div key={d} className="flex flex-wrap items-center gap-2 text-sm">
                      <label className="flex w-32 items-center gap-2">
                        <input type="checkbox" checked={!!h} disabled={!canSettings} onChange={(e) => setDay(d, e.target.checked ? ["09:00", "18:00"] : null)} />
                        {t(`inbox.day.${d}` as Key)}
                      </label>
                      {h ? (
                        <>
                          <input type="time" value={h[0]} disabled={!canSettings} onChange={(e) => setDay(d, [e.target.value, h[1]])} className="h-8 rounded-md border border-line px-2" />
                          <span className="text-ink-faint">–</span>
                          <input type="time" value={h[1]} disabled={!canSettings} onChange={(e) => setDay(d, [h[0], e.target.value])} className="h-8 rounded-md border border-line px-2" />
                        </>
                      ) : <span className="text-ink-faint">{t("inbox.closed_day")}</span>}
                    </div>
                  );
                })}
              </div>
            </div>
            {canSettings && <Button variant="primary" loading={save.isPending} onClick={() => save.mutate(draft)}>{t("common.save" as Key)}</Button>}
          </section>
        )}
      </div>
    </Modal>
  );
}
