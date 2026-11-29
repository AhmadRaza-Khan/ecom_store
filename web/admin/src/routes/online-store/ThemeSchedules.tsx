// Scheduled theme publishing (specs-v2/57): a theme goes live at a time,
// and optionally the theme live before comes back at another.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CalendarClock } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { fromLocalInput } from "../../lib/content";
import { Badge, Banner, Button, Card, Field, Input, Modal, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

type Schedule = { id: string; theme_id: string; theme_name: string; publish_at: string; revert_at: string | null; status: string; error: string | null };

const useSchedules = (id: string | undefined) => useQuery({ queryKey: ["store", id, "theme-schedules"], enabled: !!id,
  queryFn: () => api<{ data: Schedule[] }>(storePath(id!, "/theme-schedules")).then((r) => r.data) });

export function ThemeSchedulesCard() {
  const { t, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useSchedules(id);
  const cancel = useMutation({
    mutationFn: (sid: string) => api(storePath(id!, `/theme-schedules/${sid}`), { method: "DELETE" }),
    onSuccess: () => { toast(t("tsch.cancelled")); void qc.invalidateQueries({ queryKey: ["store", id, "theme-schedules"] }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const open = (q.data ?? []).filter((s) => s.status === "scheduled" || (s.status === "published" && s.revert_at) || s.status === "failed");
  if (open.length === 0) return null;
  const when = (iso: string) => date(iso, { dateStyle: "medium", timeStyle: "short" });
  return (
    <Card title={t("tsch.title")}>
      <ul className="-mx-5 -mb-5 divide-y divide-stone-100 border-t border-stone-100">
        {open.map((s) => (
          <li key={s.id} className="flex flex-wrap items-center gap-3 px-5 py-3 text-sm">
            <CalendarClock className="size-4 text-stone-500" />
            <div className="min-w-0 flex-1">
              <p className="font-medium">{s.theme_name}</p>
              <p className="text-xs text-stone-500">
                {s.status === "scheduled" ? t("tsch.goes_live", { when: when(s.publish_at) }) : s.status === "failed" ? (s.error ?? "") : t("tsch.live_since", { when: when(s.publish_at) })}
                {s.revert_at && s.status !== "failed" && ` · ${t("tsch.switches_back", { when: when(s.revert_at) })}`}
              </p>
            </div>
            <Badge tone={s.status === "failed" ? "critical" : s.status === "scheduled" ? "info" : "success"}>{t(`tsch.status.${s.status}` as Key)}</Badge>
            {can("online_store.themes.publish") && s.status !== "failed" && (
              <Button variant="plain" loading={cancel.isPending && cancel.variables === s.id} onClick={() => cancel.mutate(s.id)}>
                {s.status === "scheduled" ? t("tsch.cancel") : t("tsch.keep")}
              </Button>
            )}
          </li>
        ))}
      </ul>
    </Card>
  );
}

export function ScheduleModal({ theme, onClose }: { theme: { id: string; name: string }; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [at, setAt] = useState("");
  const [back, setBack] = useState("");
  const save = useMutation({
    mutationFn: () => api(storePath(id!, "/theme-schedules"), { body: { theme_id: theme.id, publish_at: fromLocalInput(at), revert_at: fromLocalInput(back) } }),
    onSuccess: () => { toast(t("tsch.saved", { name: theme.name })); void qc.invalidateQueries({ queryKey: ["store", id, "theme-schedules"] }); onClose(); },
  });
  const err = save.error;
  const fieldMsg = (f: string) => (err instanceof ApiError ? err.errors.find((x) => x.field === f)?.message : undefined);
  return (
    <Modal open title={t("tsch.modal_title", { name: theme.name })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!at} loading={save.isPending} onClick={() => save.mutate()}>{t("tsch.schedule")}</Button></>}>
      <div className="space-y-4">
        {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
        <Field label={t("tsch.publish_at")} error={fieldMsg("publish_at") ?? fieldMsg("theme_id")}>
          <Input type="datetime-local" value={at} onChange={(e) => setAt(e.target.value)} />
        </Field>
        <Field label={t("tsch.revert_at")} hint={t("tsch.revert_hint")} optional error={fieldMsg("revert_at")}>
          <Input type="datetime-local" value={back} onChange={(e) => setBack(e.target.value)} />
        </Field>
        <p className="text-xs text-stone-500">{t("tsch.hint")}</p>
      </div>
    </Modal>
  );
}
