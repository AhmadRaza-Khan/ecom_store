import { lazy, Suspense, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Policy } from "../../lib/content";
import { Banner, Button, Card, ErrorState, Field, Input, Page, SaveBar, Skeleton, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { BackToSettings } from "./Settings";

const RichText = lazy(() => import("../../components/RichText"));
const order = ["refund", "privacy", "terms", "shipping", "contact", "legal"];

type Form = Record<string, { title: string; body_html: string; version: number }>;
const toForm = (list: Policy[]): Form => Object.fromEntries(list.map((p) => [p.kind, { title: p.title, body_html: p.body_html, version: p.version }]));

// Settings > Policies. Every policy saves on one Save.
export function PoliciesSettings() {
  const { t } = useI18n();
  const { id, summary, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const list = useQuery({ queryKey: ["store", id, "policies"], enabled: !!id, queryFn: () => api<{ data: Policy[] }>(storePath(id!, "/policies")) });
  const [form, setForm] = useState<Form>({});
  const [base, setBase] = useState<Form>({});
  const [open, setOpen] = useState<string | null>(null);
  useEffect(() => { if (list.data) { setForm(toForm(list.data.data)); setBase(toForm(list.data.data)); } }, [list.data]);
  const disabled = !can("settings.general");
  const changed = Object.keys(form).filter((k) => JSON.stringify(form[k]) !== JSON.stringify(base[k]));
  const save = useMutation({
    mutationFn: async () => {
      for (const k of changed) await api(storePath(id!, `/policies/${k}`), { method: "PUT", body: form[k] });
    },
    onSuccess: () => { toast(t("common.saved")); qc.invalidateQueries({ queryKey: ["store", id, "policies"] }); },
    onError: (e) => { toast(e instanceof ApiError && e.status === 409 ? t("product.conflict") : e.message, true); qc.invalidateQueries({ queryKey: ["store", id, "policies"] }); },
  });
  if (list.isPending || list.isError) {
    return <Page title={t("policies.title")} back={<BackToSettings />} narrow>{list.isError ? <ErrorState error={list.error} /> : <Card><Skeleton lines={6} /></Card>}</Page>;
  }
  const byKind = new Map(list.data.data.map((p) => [p.kind, p]));
  const storefront = summary.data?.storefront_url ?? "";
  return (
    <Page title={t("policies.title")} back={<BackToSettings />} narrow>
      {!disabled && <SaveBar dirty={changed.length > 0} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setForm(base)} />}
      <p className="-mt-2 text-sm text-stone-600">{t("policies.hint")}</p>
      <Banner tone="info">{t("policies.notice")}</Banner>
      {order.filter((k) => form[k]).map((k) => {
        const p = byKind.get(k)!;
        const f = form[k];
        const isOpen = open === k;
        return (
          <Card key={k} title={f.title || p.title} actions={<div className="flex gap-1">
            {base[k].body_html && <a href={`${storefront}/policies/${p.handle}`} target="_blank" rel="noreferrer"><Button variant="plain">{t("policies.view")}<ExternalLink className="size-3.5 rtl:-scale-x-100" /></Button></a>}
            {!disabled && <Button variant="plain" onClick={() => setOpen(isOpen ? null : k)}>{t("common.edit")}</Button>}
          </div>}>
            {isOpen ? (
              <div className="space-y-3">
                <Field label={t("pages.col.title")}><Input value={f.title} onChange={(e) => setForm({ ...form, [k]: { ...f, title: e.target.value } })} /></Field>
                <div className="flex justify-end"><GenerateButton feature="policy_draft" context={{ policy: f.title || p.title, kind: k, current: f.body_html }}
                  onUse={(g) => setForm((x) => ({ ...x, [k]: { ...x[k], body_html: String(g.body_html ?? "") } }))} /></div>
                <Suspense fallback={<div className="min-h-40 rounded-lg border border-stone-300" />}>
                  <RichText label={f.title} value={f.body_html} onChange={(h) => setForm((x) => ({ ...x, [k]: { ...x[k], body_html: h } }))} />
                </Suspense>
              </div>
            ) : f.body_html
              ? <div className="line-clamp-3 text-sm text-stone-600">{f.body_html.replace(/<[^>]*>/g, " ").replace(/\s+/g, " ").trim()}</div>
              : <p className="text-sm text-stone-500">{t("policies.empty")}</p>}
          </Card>
        );
      })}
    </Page>
  );
}
