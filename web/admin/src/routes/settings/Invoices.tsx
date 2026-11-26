// Settings › Invoices (specs 15 §2, §6): when tax invoices are issued, their
// numbering, the printed layout (a Liquid template) and the register of
// issued invoices and credit notes.
import { useEffect, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Download, FileText } from "lucide-react";
import { api, ApiError, download, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, ErrorState, Field, fieldError, Input, Page, SaveBar, Skeleton, Textarea, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

type Settings = {
  issue_on: "paid" | "fulfilled" | "manual"; email_customer: boolean; invoice_prefix: string; credit_prefix: string; notes: string;
  bilingual: boolean; template: string; custom_template: boolean; version: number;
};
export type InvoiceDoc = {
  id: string; kind: "invoice" | "credit_note"; number: string; order_id: string; order_name: string; original_number?: string; issued_at: string;
  currency: string; buyer: { name: string }; totals: { net: number; tax: number; gross: number }; einvoice_status: string;
};
type Summary = { legal_name?: string; tax_registration_no?: string };

const minor = (n: number, cur: string) => n / 10 ** (cur === "KWD" || cur === "BHD" || cur === "OMR" || cur === "JOD" ? 3 : 2);

export function InvoiceSettings() {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "invoice-settings"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Settings>(storePath(id!, "/invoice-settings")) });
  const store = useQuery({ queryKey: ["store", id, "/settings/general"], enabled: !!id && can("settings.general"),
    queryFn: () => api<Summary>(storePath(id!, "/settings/general")) });
  const [f, setF] = useState<Settings | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<Settings>(storePath(id!, "/invoice-settings"), { method: "PUT", body: f }),
    onSuccess: (s) => { qc.setQueryData(key, s); toast(t("common.saved")); },
  });
  const edit = can("settings.taxes");
  if (q.isError) return <Page title={t("invoice.title")} back={<BackToSettings />}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data || !f) return <Page title={t("invoice.title")} back={<BackToSettings />}><Card><Skeleton lines={6} /></Card></Page>;
  const err = save.error;
  const missing = store.data && (!store.data.legal_name || !store.data.tax_registration_no);
  return (
    <Page title={t("invoice.title")} description={t("invoice.description")} back={<BackToSettings />}>
      {edit && <SaveBar dirty={JSON.stringify(f) !== JSON.stringify(q.data)} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(q.data!)} />}
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      {missing && (
        <Banner tone="warning">
          {t("invoice.missing_legal")}{" "}
          <Link to="/store/$handle/settings/store-profile" params={{ handle }} className="font-medium underline">{t("invoice.store_profile")}</Link>
        </Banner>
      )}
      <div className="grid gap-4 lg:grid-cols-2">
        <Card title={t("invoice.issuing")}>
          <div className="space-y-4">
            <fieldset className="space-y-2 text-sm">
              <legend className="mb-1 font-medium">{t("invoice.issue_on")}</legend>
              {(["paid", "fulfilled", "manual"] as const).map((k) => (
                <label key={k} className="flex items-start gap-2">
                  <input type="radio" className="mt-0.5" disabled={!edit} checked={f.issue_on === k} onChange={() => setF({ ...f, issue_on: k })} />
                  <span><span className="font-medium">{t(`invoice.issue_on.${k}`)}</span><span className="block text-ink-muted">{t(`invoice.issue_on.${k}_hint`)}</span></span>
                </label>
              ))}
            </fieldset>
            <label className="flex items-start gap-2 text-sm">
              <input type="checkbox" className="mt-0.5" disabled={!edit} checked={f.email_customer} onChange={(e) => setF({ ...f, email_customer: e.target.checked })} />
              <span><span className="font-medium">{t("invoice.email_customer")}</span><span className="block text-ink-muted">{t("invoice.email_customer_hint")}</span></span>
            </label>
            <label className="flex items-start gap-2 text-sm">
              <input type="checkbox" className="mt-0.5" disabled={!edit} checked={f.bilingual} onChange={(e) => setF({ ...f, bilingual: e.target.checked })} />
              <span><span className="font-medium">{t("invoice.bilingual")}</span><span className="block text-ink-muted">{t("invoice.bilingual_hint")}</span></span>
            </label>
          </div>
        </Card>
        <Card title={t("invoice.numbering")}>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={t("invoice.invoice_prefix")} hint={t("invoice.prefix_hint", { example: f.invoice_prefix.replace("{year}", String(new Date().getFullYear())) + "000001" })}
              error={fieldError(err, "invoice_prefix")}>
              <Input dir="ltr" disabled={!edit} value={f.invoice_prefix} onChange={(e) => setF({ ...f, invoice_prefix: e.target.value })} />
            </Field>
            <Field label={t("invoice.credit_prefix")} hint={t("invoice.prefix_hint", { example: f.credit_prefix.replace("{year}", String(new Date().getFullYear())) + "000001" })}
              error={fieldError(err, "credit_prefix")}>
              <Input dir="ltr" disabled={!edit} value={f.credit_prefix} onChange={(e) => setF({ ...f, credit_prefix: e.target.value })} />
            </Field>
          </div>
          <p className="mt-3 text-xs text-ink-muted">{t("invoice.numbering_hint")}</p>
          <div className="mt-4">
            <Field label={t("invoice.notes")} optional hint={t("invoice.notes_hint")} error={fieldError(err, "notes")}>
              <Textarea rows={3} maxLength={2000} disabled={!edit} value={f.notes} onChange={(e) => setF({ ...f, notes: e.target.value })} />
            </Field>
          </div>
        </Card>
      </div>
      <TemplateCard f={f} setF={setF} edit={edit} error={err} />
      <Register />
    </Page>
  );
}

function TemplateCard({ f, setF, edit, error }: { f: Settings; setF: (s: Settings) => void; edit: boolean; error: unknown }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [html, setHtml] = useState("");
  const preview = useMutation({
    mutationFn: () => api<{ html: string }>(storePath(id!, "/invoice-settings/preview"), { body: { template: f.template, bilingual: f.bilingual } }),
    onSuccess: (r) => setHtml(r.html),
  });
  useEffect(() => { const h = setTimeout(() => preview.mutate(), 500); return () => clearTimeout(h); }, [f.template, f.bilingual]); // eslint-disable-line react-hooks/exhaustive-deps
  return (
    <Card title={t("invoice.template")} description={t("invoice.template_hint")}>
      <div className="space-y-4">
        <Field label={t("invoice.template_code")} error={fieldError(error, "template") ?? (preview.error ? preview.error.message : undefined)}>
          <Textarea dir="ltr" rows={14} spellCheck={false} disabled={!edit} className="font-mono text-xs" value={f.template}
            onChange={(e) => setF({ ...f, template: e.target.value })} />
        </Field>
        <div className="space-y-2">
          <div className="text-sm font-medium">{t("invoice.preview")}</div>
          {/* The preview runs no scripts and loads nothing (sandbox + the page's own CSP). */}
          <iframe title={t("invoice.preview")} sandbox="" srcDoc={html} className="h-[900px] w-full rounded-lg border border-line bg-white" />
        </div>
      </div>
    </Card>
  );
}

function Register() {
  const { t, date, money } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");
  const qs = new URLSearchParams({ ...(from && { from }), ...(to && { to }) }).toString();
  const q = useQuery({ queryKey: ["store", id, "invoices", qs], enabled: !!id,
    queryFn: () => api<{ data: InvoiceDoc[] }>(storePath(id!, `/invoices${qs ? `?${qs}` : ""}`)).then((r) => r.data) });
  const exp = useMutation({ mutationFn: () => download(storePath(id!, `/invoices/export${qs ? `?${qs}` : ""}`), "invoices.csv"), onError: (e) => toast(e.message, true) });
  return (
    <Card title={t("invoice.register")} description={t("invoice.register_hint")}
      actions={<Button size="sm" loading={exp.isPending} onClick={() => exp.mutate()}><Download className="size-4" />{t("invoice.export")}</Button>}>
      <div className="mb-3 flex flex-wrap gap-3">
        <Field label={t("invoice.from")}><Input type="date" value={from} onChange={(e) => setFrom(e.target.value)} /></Field>
        <Field label={t("invoice.to")}><Input type="date" value={to} onChange={(e) => setTo(e.target.value)} /></Field>
      </div>
      {!q.data ? <Skeleton lines={4} /> : q.data.length === 0 ? <p className="text-sm text-ink-muted">{t("invoice.none")}</p> : (
        <div className="-mx-5 overflow-x-auto">
          <table className="w-full min-w-[640px] text-sm">
            <thead className="border-y border-line bg-subtle text-start text-xs text-ink-muted">
              <tr><th className="px-5 py-2 text-start">{t("invoice.number")}</th><th className="px-3 py-2 text-start">{t("invoice.order")}</th>
                <th className="px-3 py-2 text-start">{t("invoice.customer")}</th><th className="px-3 py-2 text-start">{t("invoice.date")}</th>
                <th className="px-3 py-2 text-end">{t("invoice.tax")}</th><th className="px-3 py-2 text-end">{t("invoice.total")}</th><th className="px-5 py-2" /></tr>
            </thead>
            <tbody className="divide-y divide-line">
              {q.data.map((d) => <DocRow key={d.id} d={d} date={date} money={money} />)}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}

function DocRow({ d, date, money }: { d: InvoiceDoc; date: ReturnType<typeof useI18n>["date"]; money: ReturnType<typeof useI18n>["money"] }) {
  const { t } = useI18n();
  const sign = d.kind === "credit_note" ? -1 : 1;
  return (
    <tr>
      <td className="px-5 py-2"><span dir="ltr" className="font-medium">{d.number}</span>{d.kind === "credit_note" && <> <Badge>{t("invoice.credit_note")}</Badge></>}</td>
      <td className="px-3 py-2" dir="ltr">{d.order_name}</td>
      <td className="max-w-[12rem] truncate px-3 py-2">{d.buyer.name.split("\n").pop()}</td>
      <td className="px-3 py-2">{date(d.issued_at, { dateStyle: "medium" })}</td>
      <td className="px-3 py-2 text-end">{money(sign * minor(d.totals.tax, d.currency), d.currency)}</td>
      <td className="px-3 py-2 text-end font-medium">{money(sign * minor(d.totals.gross, d.currency), d.currency)}</td>
      <td className="px-5 py-2 text-end"><PdfButton d={d} /></td>
    </tr>
  );
}

export function PdfButton({ d }: { d: InvoiceDoc }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const m = useMutation({ mutationFn: () => download(storePath(id!, `/invoices/${d.id}/pdf`), `${d.number}.pdf`), onError: (e) => toast(e.message, true) });
  return <Button size="sm" variant="plain" loading={m.isPending} aria-label={t("invoice.download", { number: d.number })} onClick={() => m.mutate()}><FileText className="size-4" />PDF</Button>;
}

// OrderInvoicesCard is the order page's invoices: the invoice, credit notes,
// and issuing by hand.
export function OrderInvoicesCard({ orderId }: { orderId: string }) {
  const { t, date, money } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "orders", orderId, "invoices"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<{ data: InvoiceDoc[] }>(storePath(id!, `/orders/${orderId}/invoices`)).then((r) => r.data) });
  const issue = useMutation({
    mutationFn: () => api<InvoiceDoc>(storePath(id!, `/orders/${orderId}/invoices`), { body: {} }),
    onSuccess: (d) => { toast(t("invoice.issued", { number: d.number })); void qc.invalidateQueries({ queryKey: key }); },
    onError: (e) => toast(e.message, true),
  });
  const hasInvoice = q.data?.some((d) => d.kind === "invoice");
  return (
    <Card title={t("invoice.order_card")}
      actions={!hasInvoice && q.data && can("orders.edit") && <Button size="sm" loading={issue.isPending} onClick={() => issue.mutate()}>{t("invoice.issue")}</Button>}>
      {!q.data ? <Skeleton lines={2} /> : q.data.length === 0 ? <p className="text-sm text-ink-muted">{t("invoice.order_none")}</p> : (
        <ul className="-my-1 divide-y divide-line">
          {q.data.map((d) => (
            <li key={d.id} className="flex flex-wrap items-center gap-2 py-2 text-sm">
              <div className="min-w-0 flex-1">
                <div className="font-medium" dir="ltr">{d.number}</div>
                <div className="text-xs text-ink-muted">
                  {d.kind === "credit_note" ? t("invoice.credit_for", { number: d.original_number ?? "" }) : t("invoice.invoice")} · {date(d.issued_at, { dateStyle: "medium" })}
                  {" · "}{money((d.kind === "credit_note" ? -1 : 1) * minor(d.totals.gross, d.currency), d.currency)}
                </div>
              </div>
              {d.einvoice_status !== "not_required" && <Badge tone={d.einvoice_status === "accepted" ? "success" : d.einvoice_status === "rejected" ? "critical" : "info"}>
                {t(`invoice.einvoice.${d.einvoice_status}` as Key)}</Badge>}
              <PdfButton d={d} />
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}
