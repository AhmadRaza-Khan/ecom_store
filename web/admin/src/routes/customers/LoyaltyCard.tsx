// A customer's rewards points (specs-v2/50): balance, tier, history, codes;
// staff adjust points (with a note) or redeem a reward for them.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { CustomerLoyalty } from "../../lib/loyalty";
import { Badge, Banner, Button, Card, Field, fieldError, Input, Modal, Select, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

export function LoyaltyCard({ customerId }: { customerId: string }) {
  const { t, num, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "customer-loyalty", customerId];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<CustomerLoyalty>(storePath(id!, `/customers/${customerId}/loyalty`)) });
  const [modal, setModal] = useState<"" | "adjust" | "redeem" | "history">("");
  const [pts, setPts] = useState("");
  const [note, setNote] = useState("");
  const [reward, setReward] = useState("");
  const [code, setCode] = useState("");
  const adjust = useMutation({
    mutationFn: () => api<CustomerLoyalty>(storePath(id!, `/customers/${customerId}/loyalty/adjust`), { body: { points: Number(pts), note } }),
    onSuccess: (out) => { qc.setQueryData(key, out); setModal(""); setPts(""); setNote(""); toast(t("common.saved")); },
  });
  const redeem = useMutation({
    mutationFn: () => api<{ code: string }>(storePath(id!, `/customers/${customerId}/loyalty/redeem`), { body: { reward_id: reward } }),
    onSuccess: (out) => { setCode(out.code); void qc.invalidateQueries({ queryKey: key }); },
  });
  const c = q.data;
  if (!c || (!c.enabled && !c.account)) return null;
  const a = c.account;
  const manage = can("loyalty.manage");
  return (
    <Card title={t("loy.card")} actions={manage && c.enabled && <Button variant="plain" onClick={() => setModal("adjust")}>{t("loy.adjust")}</Button>}>
      {!a ? <p className="text-sm text-ink-muted">{t("loy.no_account")}</p> : (
        <div className="space-y-2 text-sm">
          <div className="flex items-baseline justify-between"><span className="text-2xl font-semibold tabular-nums">{num(a.points_available)}</span>
            {c.tier_name && <Badge tone="success">{c.tier_name}</Badge>}</div>
          {a.points_pending > 0 && <p className="text-ink-muted">{t("loy.pending_n", { n: num(a.points_pending) })}</p>}
          <p className="text-ink-muted">{t("loy.lifetime_n", { n: num(a.lifetime_points) })}{c.referred > 0 && ` · ${t("loy.referred_n", { n: c.referred })}`}</p>
          <div className="flex flex-wrap gap-2 pt-1">
            {manage && c.rewards.length > 0 && <Button size="sm" onClick={() => { setCode(""); setModal("redeem"); }}>{t("loy.redeem_for")}</Button>}
            <Button size="sm" variant="plain" onClick={() => setModal("history")}>{t("loy.history")}</Button>
          </div>
        </div>
      )}
      {modal === "adjust" && (
        <Modal open size="sm" title={t("loy.adjust")} onClose={() => setModal("")}
          footer={<><Button onClick={() => setModal("")}>{t("common.cancel")}</Button><Button variant="primary" loading={adjust.isPending} onClick={() => adjust.mutate()}>{t("common.save")}</Button></>}>
          {adjust.error && !(adjust.error instanceof ApiError && adjust.error.errors.length) && <Banner tone="critical">{adjust.error.message}</Banner>}
          <Field label={t("loy.adjust_points")} hint={t("loy.adjust_hint")} error={fieldError(adjust.error, "points")}><Input type="number" value={pts} onChange={(e) => setPts(e.target.value)} /></Field>
          <Field label={t("loy.reason")} error={fieldError(adjust.error, "note")}><Input value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} /></Field>
        </Modal>
      )}
      {modal === "redeem" && a && (
        <Modal open size="sm" title={t("loy.redeem_for")} onClose={() => setModal("")}
          footer={code ? <Button variant="primary" onClick={() => setModal("")}>{t("loy.done")}</Button>
            : <><Button onClick={() => setModal("")}>{t("common.cancel")}</Button><Button variant="primary" disabled={!reward} loading={redeem.isPending} onClick={() => redeem.mutate()}>{t("loy.redeem")}</Button></>}>
          {redeem.error && <Banner tone="critical">{redeem.error.message}</Banner>}
          {code ? <div className="space-y-2"><p className="text-sm">{t("loy.code_made")}</p><p className="rounded-lg bg-muted px-3 py-2 font-mono text-lg" dir="ltr">{code}</p></div> : (
            <Field label={t("loy.reward")}>
              <Select value={reward} onChange={(e) => setReward(e.target.value)}>
                <option value="">{t("loy.choose")}</option>
                {c.rewards.map((r) => <option key={r.id} value={r.id} disabled={a.points_available < r.points}>{r.title} · {num(r.points)}</option>)}
              </Select>
            </Field>
          )}
        </Modal>
      )}
      {modal === "history" && (
        <Modal open title={t("loy.history")} onClose={() => setModal("")}>
          {c.codes.length > 0 && <div className="space-y-1">
            <div className="text-sm font-medium">{t("loy.codes")}</div>
            {c.codes.map((x) => <div key={x.code} className="flex justify-between text-sm"><span dir="ltr" className="font-mono">{x.code}</span>
              <span className="text-ink-muted">{x.reward} · {x.used ? t("loy.used") : t("loy.until", { date: date(x.expires_at) })}</span></div>)}
          </div>}
          <ul className="divide-y divide-line text-sm">
            {c.transactions.map((x) => (
              <li key={x.id} className="flex items-center justify-between gap-3 py-2">
                <div><div>{t(`loy.txn.${x.kind}` as Key)}{x.note && <span className="text-ink-muted"> · {x.note}</span>}</div>
                  <div className="text-xs text-ink-muted">{date(x.created_at)}{x.bucket === "pending" && ` · ${t("loy.pending")}`}{x.actor && ` · ${x.actor}`}</div></div>
                <span dir="ltr" className={x.points < 0 ? "font-medium text-danger" : "font-medium"}>{x.points > 0 ? "+" : ""}{num(x.points)}</span>
              </li>
            ))}
          </ul>
        </Modal>
      )}
    </Card>
  );
}
