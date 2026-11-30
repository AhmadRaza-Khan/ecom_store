// Growth › Rewards (specs-v2/50): the points program (earning, rewards,
// tiers, expiry, referrals, the storefront button), members and referrals.
import { useEffect, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { SOCIALS, type Member, type Overview, type Program, type ReferralRow, type Reward, type Tier } from "../../lib/loyalty";
import {
  Badge, Banner, Button, Card, EmptyState, ErrorState, Field, fieldError, Input, Page, SaveBar, SegmentedViews, Select, SettingCheck, Skeleton, Switch, useToast,
} from "../../components/ui";
import type { Key } from "../../locales/en";

type Tab = "overview" | "program" | "referrals";

export function LoyaltyPage() {
  const { t } = useI18n();
  const { can } = useStore();
  const [tab, setTab] = useState<Tab>("overview");
  const tabs: { value: Tab; label: string }[] = [{ value: "overview", label: t("loy.tab.overview") }, { value: "program", label: t("loy.tab.program") }];
  if (can("loyalty.manage")) tabs.push({ value: "referrals", label: t("loy.tab.referrals") });
  return (
    <Page title={t("loy.title")} description={t("loy.subtitle")}>
      <SegmentedViews label={t("loy.title")} value={tab} onChange={setTab} items={tabs} />
      {tab === "overview" ? <OverviewTab /> : tab === "program" ? <ProgramTab /> : <ReferralsTab />}
    </Page>
  );
}

function OverviewTab() {
  const { t, num, money } = useI18n();
  const { id, handle } = useStore();
  const [q, setQ] = useState("");
  const ov = useQuery({ queryKey: ["store", id, "loyalty-overview"], enabled: !!id, queryFn: () => api<Overview>(storePath(id!, "/loyalty/overview")) });
  const members = useQuery({ queryKey: ["store", id, "loyalty-members", q], enabled: !!id,
    queryFn: () => api<{ data: Member[] }>(storePath(id!, `/loyalty/members?q=${encodeURIComponent(q)}`)).then((r) => r.data) });
  if (ov.isError) return <ErrorState error={ov.error} retry={() => ov.refetch()} />;
  const o = ov.data;
  const dec = o?.currency === "KWD" || o?.currency === "BHD" || o?.currency === "OMR" ? 1000 : 100;
  return (
    <>
      <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
        {[["loy.stat.members", o ? num(o.members) : "…"], ["loy.stat.available", o ? num(o.points_available) : "…"],
          ["loy.stat.liability", o ? money(o.liability / dec, o.currency) : "…"], ["loy.stat.redeemed", o ? num(o.redemptions_30d) : "…"]].map(([k, v]) => (
          <Card key={k}><div className="text-xs text-ink-muted">{t(k as Key)}</div><div className="text-xl font-semibold tabular-nums">{v}</div></Card>
        ))}
      </div>
      <Card title={t("loy.members")} actions={<Input className="w-56" placeholder={t("loy.search")} value={q} onChange={(e) => setQ(e.target.value)} />}>
        {!members.data ? <Skeleton lines={4} /> : members.data.length === 0 ? <EmptyState title={t("loy.no_members")} body={t("loy.no_members_body")} /> : (
          <div className="-mx-5 overflow-x-auto">
            <table className="data-table w-full text-sm">
              <thead><tr>
                <th className="px-5 py-2 text-start font-medium">{t("loy.col.customer")}</th><th className="px-3 py-2 text-start font-medium">{t("loy.col.tier")}</th>
                <th className="px-3 py-2 text-end font-medium">{t("loy.col.available")}</th><th className="px-5 py-2 text-end font-medium">{t("loy.col.pending")}</th>
              </tr></thead>
              <tbody>
                {members.data.map((m) => (
                  <tr key={m.customer_id} className="border-t border-line">
                    <td className="px-5 py-2.5"><Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: m.customer_id }} className="font-medium text-ink hover:underline">{m.name || m.email || "—"}</Link>
                      <div className="text-xs text-ink-muted" dir="ltr">{m.email}</div></td>
                    <td className="px-3 py-2.5">{m.tier ? <Badge tone="success">{m.tier}</Badge> : "—"}</td>
                    <td className="px-3 py-2.5 text-end tabular-nums">{num(m.points_available)}</td>
                    <td className="px-5 py-2.5 text-end tabular-nums text-ink-muted">{num(m.points_pending)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </>
  );
}

const newReward = (n: number): Reward => ({ id: `r${n}`, title: "", kind: "fixed_amount", points: 500, value: "", expires_days: 90, combines: false, enabled: true });
const newTier = (n: number): Tier => ({ key: `tier${n}`, name: "", threshold: "", multiplier: 100, perks: "", free_shipping: false });

function ProgramTab() {
  const { t } = useI18n();
  const { id, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const cur = summary.data?.currency ?? "QAR";
  const q = useQuery({ queryKey: ["store", id, "loyalty-program"], enabled: !!id, queryFn: () => api<Program>(storePath(id!, "/loyalty/program")) });
  const [p, setP] = useState<Program | null>(null);
  useEffect(() => { if (q.data) setP(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<Program>(storePath(id!, "/loyalty/program"), { method: "PUT", body: p }),
    onSuccess: (out) => { qc.setQueryData(["store", id, "loyalty-program"], out); toast(t("common.saved")); },
  });
  if (q.isError) return <ErrorState error={q.error} retry={() => q.refetch()} />;
  if (!p || !q.data) return <Card><Skeleton lines={8} /></Card>;
  const edit = can("loyalty.manage");
  const err = save.error;
  const dirty = JSON.stringify(p) !== JSON.stringify(q.data);
  const setEarn = (x: Partial<Program["earn"]>) => setP({ ...p, earn: { ...p.earn, ...x } });
  const setReward = (i: number, x: Partial<Reward>) => setP({ ...p, rewards: p.rewards.map((r, k) => (k === i ? { ...r, ...x } : r)) });
  const setTier = (i: number, x: Partial<Tier>) => setP({ ...p, tiers: p.tiers.map((r, k) => (k === i ? { ...r, ...x } : r)) });
  const numIn = (v: number, onChange: (n: number) => void, w = "w-28") =>
    <Input type="number" min={0} className={w} disabled={!edit} value={v} onChange={(e) => onChange(Number(e.target.value))} />;
  return (
    <div className="space-y-5">
      {edit && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setP(q.data!)} />}
      {err && <Banner tone="critical">{err instanceof ApiError && err.errors[0] ? err.errors[0].message : err.message}</Banner>}
      <Card>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div><div className="font-medium">{t("loy.on")}</div><p className="text-[13px] text-ink-muted">{t("loy.on_hint")}</p></div>
          <Switch checked={p.enabled} disabled={!edit} label={t("loy.on")} onChange={(v) => setP({ ...p, enabled: v })} />
        </div>
        <div className="mt-4 grid gap-3 sm:grid-cols-3">
          <Field label={t("loy.name")} error={fieldError(err, "name")}><Input disabled={!edit} value={p.name} onChange={(e) => setP({ ...p, name: e.target.value })} /></Field>
          <Field label={t("loy.points_name")}><Input disabled={!edit} value={p.earn.points_name} onChange={(e) => setEarn({ points_name: e.target.value })} /></Field>
          <Field label={t("loy.points_name_ar")}><Input dir="rtl" disabled={!edit} value={p.earn.points_name_ar} onChange={(e) => setEarn({ points_name_ar: e.target.value })} /></Field>
        </div>
      </Card>

      <Card title={t("loy.earning")} description={t("loy.earning_hint")}>
        <div className="space-y-4 text-sm">
          <div className="flex flex-wrap items-center gap-2">
            {numIn(p.earn.points_per_unit, (n) => setEarn({ points_per_unit: n }), "w-24")}<span>{t("loy.per_unit", { cur })}</span>
            <Select className="w-auto" disabled={!edit} value={p.earn.rounding} onChange={(e) => setEarn({ rounding: e.target.value as "floor" })}>
              {(["floor", "round", "ceil"] as const).map((r) => <option key={r} value={r}>{t(`loy.rounding.${r}` as Key)}</option>)}
            </Select>
          </div>
          <div className="flex flex-wrap gap-4">
            <SettingCheck label={t("loy.include_shipping")} checked={p.earn.include_shipping} disabled={!edit} onChange={(v) => setEarn({ include_shipping: v })} />
            <SettingCheck label={t("loy.include_tax")} checked={p.earn.include_tax} disabled={!edit} onChange={(v) => setEarn({ include_tax: v })} />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <span>{t("loy.release")}</span>
            <Select className="w-auto" disabled={!edit} value={p.earn.release_after} onChange={(e) => setEarn({ release_after: e.target.value as "fulfilled" })}>
              <option value="fulfilled">{t("loy.release.fulfilled")}</option><option value="delivered">{t("loy.release.delivered")}</option>
            </Select>
            <span>+</span>{numIn(p.earn.return_days, (n) => setEarn({ return_days: n }), "w-20")}<span>{t("loy.days")}</span>
          </div>
          <div className="grid gap-3 sm:grid-cols-4">
            {(["signup_bonus", "first_order_bonus", "birthday_bonus", "review_bonus"] as const).map((k) => (
              <Field key={k} label={t(`loy.${k}` as Key)} error={fieldError(err, `earn.${k}`)}>{numIn(p.earn[k], (n) => setEarn({ [k]: n }), "w-full")}</Field>
            ))}
          </div>
          <div className="space-y-2">
            <div className="font-medium">{t("loy.social")}</div>
            <p className="text-[13px] text-ink-muted">{t("loy.social_hint")}</p>
            {SOCIALS.map((n) => {
              const v = p.earn.social[n] ?? { url: "", points: 0 };
              return (
                <div key={n} className="grid grid-cols-[100px_1fr_100px] items-center gap-2">
                  <span>{t(`loy.social.${n}` as Key)}</span>
                  <Input dir="ltr" placeholder="https://" disabled={!edit} value={v.url} onChange={(e) => setEarn({ social: { ...p.earn.social, [n]: { ...v, url: e.target.value } } })} />
                  <Input type="number" min={0} disabled={!edit} value={v.points} onChange={(e) => setEarn({ social: { ...p.earn.social, [n]: { ...v, points: Number(e.target.value) } } })} />
                </div>
              );
            })}
          </div>
        </div>
      </Card>

      <Card title={t("loy.rewards")} description={t("loy.rewards_hint")}>
        <div className="space-y-3">
          {p.rewards.map((r, i) => (
            <div key={i} className="rounded-lg border border-line p-3">
              <div className="grid gap-2 sm:grid-cols-[1fr_1fr_120px_auto]">
                <Input placeholder={t("loy.reward_title")} disabled={!edit} value={r.title} onChange={(e) => setReward(i, { title: e.target.value })} />
                <Select disabled={!edit} value={r.kind} onChange={(e) => setReward(i, { kind: e.target.value as Reward["kind"] })}>
                  {(["fixed_amount", "percentage", "free_shipping", "free_product"] as const).map((k) => <option key={k} value={k}>{t(`loy.kind.${k}` as Key)}</option>)}
                </Select>
                <Input type="number" min={1} disabled={!edit} value={r.points} aria-label={t("loy.points")} onChange={(e) => setReward(i, { points: Number(e.target.value) })} />
                {edit && <button type="button" aria-label={t("common.delete")} className="rounded p-2 text-danger hover:bg-muted" onClick={() => setP({ ...p, rewards: p.rewards.filter((_, k) => k !== i) })}><Trash2 className="size-4" /></button>}
              </div>
              <div className="mt-2 flex flex-wrap items-center gap-2 text-sm">
                {(r.kind === "fixed_amount" || r.kind === "percentage") && <><span>{r.kind === "percentage" ? "%" : cur}</span>
                  <Input className="w-24" dir="ltr" disabled={!edit} value={r.value ?? ""} onChange={(e) => setReward(i, { value: e.target.value })} /></>}
                {r.kind === "free_product" && <Input className="w-80" dir="ltr" placeholder={t("loy.variant_id")} disabled={!edit} value={r.variant_id ?? ""}
                  onChange={(e) => setReward(i, { variant_id: e.target.value || null })} />}
                <span className="text-ink-muted">{t("loy.min_order", { cur })}</span>
                <Input className="w-24" dir="ltr" disabled={!edit} value={r.min_order ?? ""} onChange={(e) => setReward(i, { min_order: e.target.value })} />
                <span className="text-ink-muted">{t("loy.valid_days")}</span>
                <Input type="number" min={1} className="w-20" disabled={!edit} value={r.expires_days} onChange={(e) => setReward(i, { expires_days: Number(e.target.value) })} />
                {p.tiers.length > 0 && <Select className="w-auto" disabled={!edit} value={r.min_tier ?? ""} onChange={(e) => setReward(i, { min_tier: e.target.value })}>
                  <option value="">{t("loy.all_tiers")}</option>{p.tiers.map((x) => <option key={x.key} value={x.key}>{x.name || x.key}+</option>)}
                </Select>}
                <label className="flex items-center gap-1.5"><input type="checkbox" disabled={!edit} checked={r.combines} onChange={(e) => setReward(i, { combines: e.target.checked })} />{t("loy.combines")}</label>
                <label className="flex items-center gap-1.5"><input type="checkbox" disabled={!edit} checked={r.enabled} onChange={(e) => setReward(i, { enabled: e.target.checked })} />{t("loy.offered")}</label>
              </div>
              {fieldError(err, `rewards.${i}.title`) ?? fieldError(err, `rewards.${i}.value`) ?? fieldError(err, `rewards.${i}.points`)
                ? <p className="mt-1 text-xs text-danger">{fieldError(err, `rewards.${i}.title`) ?? fieldError(err, `rewards.${i}.value`) ?? fieldError(err, `rewards.${i}.points`)}</p> : null}
            </div>
          ))}
          {edit && <Button size="sm" onClick={() => setP({ ...p, rewards: [...p.rewards, newReward(p.rewards.length + 1)] })}><Plus className="size-4" />{t("loy.add_reward")}</Button>}
        </div>
      </Card>

      <Card title={t("loy.tiers")} description={t("loy.tiers_hint")}>
        <div className="mb-3 flex flex-wrap items-center gap-2 text-sm">
          <span>{t("loy.tier_basis")}</span>
          <Select className="w-auto" disabled={!edit} value={p.tier_rules.basis} onChange={(e) => setP({ ...p, tier_rules: { ...p.tier_rules, basis: e.target.value as "spend" } })}>
            <option value="spend">{t("loy.basis.spend")}</option><option value="points">{t("loy.basis.points")}</option>
          </Select>
          <span>{t("loy.over")}</span>
          <Select className="w-auto" disabled={!edit} value={p.tier_rules.period_months} onChange={(e) => setP({ ...p, tier_rules: { ...p.tier_rules, period_months: Number(e.target.value) } })}>
            <option value={12}>{t("loy.period.12")}</option><option value={0}>{t("loy.period.0")}</option>
          </Select>
        </div>
        <div className="space-y-2">
          {p.tiers.map((x, i) => (
            <div key={i} className="grid gap-2 sm:grid-cols-[1fr_120px_100px_2fr_auto]">
              <Input placeholder={t("loy.tier_name")} disabled={!edit} value={x.name} onChange={(e) => setTier(i, { name: e.target.value, key: x.key || e.target.value.toLowerCase().replace(/[^a-z0-9]/g, "") })} />
              <Input placeholder={p.tier_rules.basis === "spend" ? cur : t("loy.points")} dir="ltr" disabled={!edit} value={x.threshold} onChange={(e) => setTier(i, { threshold: e.target.value })} />
              <Select disabled={!edit} value={x.multiplier} onChange={(e) => setTier(i, { multiplier: Number(e.target.value) })}>
                {[100, 125, 150, 200, 300].map((m) => <option key={m} value={m}>{m / 100}×</option>)}
              </Select>
              <Input placeholder={t("loy.perks")} disabled={!edit} value={x.perks} onChange={(e) => setTier(i, { perks: e.target.value })} />
              {edit && <button type="button" aria-label={t("common.delete")} className="rounded p-2 text-danger hover:bg-muted" onClick={() => setP({ ...p, tiers: p.tiers.filter((_, k) => k !== i) })}><Trash2 className="size-4" /></button>}
            </div>
          ))}
          {fieldError(err, "tiers") && <p className="text-xs text-danger">{fieldError(err, "tiers")}</p>}
          {edit && <Button size="sm" onClick={() => setP({ ...p, tiers: [...p.tiers, newTier(p.tiers.length + 1)] })}><Plus className="size-4" />{t("loy.add_tier")}</Button>}
          <p className="text-[13px] text-ink-muted">{t("loy.tier_discounts_hint")}</p>
        </div>
      </Card>

      <Card title={t("loy.expiry")}>
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span>{t("loy.expire_after")}</span>{numIn(p.expiry.inactive_months, (n) => setP({ ...p, expiry: { ...p.expiry, inactive_months: n } }), "w-20")}
          <span>{t("loy.months_inactive")}</span>
          <span>{t("loy.remind")}</span>{numIn(p.expiry.reminder_days, (n) => setP({ ...p, expiry: { ...p.expiry, reminder_days: n } }), "w-20")}<span>{t("loy.days_before")}</span>
        </div>
      </Card>

      <Card title={t("loy.referrals")} description={t("loy.referrals_hint")}>
        <div className="space-y-3 text-sm">
          <SettingCheck label={t("loy.referrals_on")} checked={p.referral.enabled} disabled={!edit} onChange={(v) => setP({ ...p, referral: { ...p.referral, enabled: v } })} />
          <div className="flex flex-wrap items-center gap-2">
            <span>{t("loy.friend_gets")}</span>
            <Input className="w-24" dir="ltr" disabled={!edit} value={p.referral.friend_value} onChange={(e) => setP({ ...p, referral: { ...p.referral, friend_value: e.target.value } })} />
            <Select className="w-auto" disabled={!edit} value={p.referral.friend_kind} onChange={(e) => setP({ ...p, referral: { ...p.referral, friend_kind: e.target.value as "percentage" } })}>
              <option value="percentage">%</option><option value="fixed_amount">{cur}</option>
            </Select>
            <span>{t("loy.referrer_gets")}</span>{numIn(p.referral.referrer_points, (n) => setP({ ...p, referral: { ...p.referral, referrer_points: n } }), "w-24")}
            <span>{t("loy.points")}</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <span>{t("loy.cap")}</span>{numIn(p.referral.monthly_cap, (n) => setP({ ...p, referral: { ...p.referral, monthly_cap: n } }), "w-20")}<span>{t("loy.cap_unit")}</span>
          </div>
          {fieldError(err, "referral.friend_value") && <p className="text-xs text-danger">{fieldError(err, "referral.friend_value")}</p>}
        </div>
      </Card>

      <Card title={t("loy.launcher")}>
        <div className="flex flex-wrap items-center gap-4 text-sm">
          <SettingCheck label={t("loy.launcher_on")} description={t("loy.launcher_hint")} checked={p.launcher.enabled} disabled={!edit} onChange={(v) => setP({ ...p, launcher: { ...p.launcher, enabled: v } })} />
          <Select className="w-auto" disabled={!edit} value={p.launcher.position} onChange={(e) => setP({ ...p, launcher: { ...p.launcher, position: e.target.value as "end" } })}>
            <option value="end">{t("loy.position.end")}</option><option value="start">{t("loy.position.start")}</option>
          </Select>
        </div>
      </Card>
    </div>
  );
}

function ReferralsTab() {
  const { t, relative } = useI18n();
  const { id, handle } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [status, setStatus] = useState("");
  const list = useQuery({ queryKey: ["store", id, "referrals", status], enabled: !!id,
    queryFn: () => api<{ data: ReferralRow[] }>(storePath(id!, `/loyalty/referrals${status ? `?status=${status}` : ""}`)).then((r) => r.data) });
  const review = useMutation({
    mutationFn: ({ rid, approve }: { rid: string; approve: boolean }) => api(storePath(id!, `/loyalty/referrals/${rid}/${approve ? "approve" : "reject"}`), { method: "POST" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "referrals"] }); toast(t("common.saved")); },
    onError: (e) => toast((e as Error).message, true),
  });
  return (
    <Card>
      <SegmentedViews className="mb-4" label={t("loy.tab.referrals")} value={status} onChange={setStatus}
        items={["", "flagged", "ordered", "rewarded"].map((s) => ({ value: s, label: s ? t(`loy.ref.${s}` as Key) : t("loy.all") }))} />
      {!list.data ? <Skeleton lines={4} /> : list.data.length === 0 ? <EmptyState title={t("loy.no_referrals")} body={t("loy.no_referrals_body")} /> : (
        <div className="-mx-5 overflow-x-auto">
          <table className="data-table w-full text-sm">
            <tbody>
              {list.data.map((r) => (
                <tr key={r.id} className="border-t border-line">
                  <td className="px-5 py-2.5"><Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: r.referrer_customer_id }} className="font-medium hover:underline">{r.referrer_name || "—"}</Link>
                    <span className="text-ink-muted"> → </span>{r.referee_customer_id ? <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: r.referee_customer_id }} className="hover:underline">{r.referee_name || t("loy.friend")}</Link> : "—"}
                    {r.referee_order_name && <span className="text-ink-muted"> · {r.referee_order_name}</span>}</td>
                  <td className="px-3 py-2.5"><Badge tone={r.status === "rewarded" ? "success" : r.status === "flagged" ? "warning" : undefined}>{t(`loy.ref.${r.status}` as Key)}</Badge>
                    {r.fraud_flags.map((f) => <span key={f} className="ms-1 text-xs text-danger">{t(`loy.flag.${f}` as Key)}</span>)}</td>
                  <td className="px-3 py-2.5 text-ink-muted">{relative(r.created_at)}</td>
                  <td className="px-5 py-2.5 text-end">{r.status === "flagged" && <span className="inline-flex gap-2">
                    <Button size="sm" onClick={() => review.mutate({ rid: r.id, approve: true })}>{t("loy.approve")}</Button>
                    <Button size="sm" variant="plain" onClick={() => review.mutate({ rid: r.id, approve: false })}>{t("loy.reject")}</Button></span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}
