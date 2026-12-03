// Apps from developers on Installed apps (specs-v2/43): their pages, theme
// blocks and embeds, checkout functions, checkout extensions and pixels, an
// update that needs approval, and uninstall.
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { Blocks } from "lucide-react";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { usePartnerApps, useSetEmbed, useSetExtension, useSetFunction, useUninstallPartnerApp, type AppEmbed, type AppExtension, type AppFunction, type EmbedSetting,
  type PartnerApp } from "../../lib/partnerapps";
import { Badge, Banner, Button, Card, Input, Modal, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";
import { AppChargesModal } from "./Listings";

export function PartnerAppsCard() {
  const { t } = useI18n();
  const { can } = useStore();
  const q = usePartnerApps();
  const [embeds, setEmbeds] = useState<PartnerApp | null>(null);
  const [fns, setFns] = useState<PartnerApp | null>(null);
  const [exts, setExts] = useState<{ app: PartnerApp; kind: "checkout-extensions" | "pixels" } | null>(null);
  const [removing, setRemoving] = useState<PartnerApp | null>(null);
  const [charges, setCharges] = useState<PartnerApp | null>(null);
  if (!q.data?.length) return null;
  return (
    <Card title={t("papp.title")} description={t("papp.hint")}>
      <ul className="-my-3 divide-y divide-line">
        {q.data.map((a) => <PartnerAppRow key={a.id} a={a} onEmbeds={() => setEmbeds(a)} onFunctions={() => setFns(a)}
          onExtensions={(kind) => setExts({ app: a, kind })} onCharges={can("billing.view") ? () => setCharges(a) : undefined} onRemove={can("apps.manage") ? () => setRemoving(a) : undefined} />)}
      </ul>
      {embeds && <EmbedsModal a={q.data.find((x) => x.id === embeds.id) ?? embeds} onClose={() => setEmbeds(null)} />}
      {fns && <FunctionsModal a={q.data.find((x) => x.id === fns.id) ?? fns} onClose={() => setFns(null)} />}
      {exts && <ExtensionsModal a={q.data.find((x) => x.id === exts.app.id) ?? exts.app} kind={exts.kind} onClose={() => setExts(null)} />}
      {removing && <UninstallPartner a={removing} onClose={() => setRemoving(null)} />}
      {charges && <AppChargesModal app={charges.id} name={charges.name} onClose={() => setCharges(null)} />}
    </Card>
  );
}

function PartnerAppRow({ a, onEmbeds, onFunctions, onExtensions, onCharges, onRemove }: {
  a: PartnerApp; onEmbeds: () => void; onFunctions: () => void; onExtensions: (kind: "checkout-extensions" | "pixels") => void; onCharges?: () => void; onRemove?: () => void;
}) {
  const { t } = useI18n();
  const { handle, can } = useStore();
  const link = "font-medium text-brand hover:underline";
  return (
    <li className="flex flex-wrap items-start gap-3 py-3 sm:flex-nowrap">
      <span className="flex size-10 shrink-0 items-center justify-center rounded-xl bg-muted text-ink-muted"><Blocks className="size-5" strokeWidth={1.75} aria-hidden /></span>
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium text-ink">{a.name}</span>
          {a.version && <span className="text-xs text-ink-subtle">v{a.version}</span>}
          {a.disabled ? <Badge tone="critical">{t("papp.disabled")}</Badge> : <Badge tone="success">{t("astore.active")}</Badge>}
          {a.update && <Badge tone="warning">{t("papp.update")}</Badge>}
        </div>
        <p className="mt-0.5 text-[13px] text-ink-muted">{t("papp.by", { developer: a.developer || "—" })}</p>
        {a.update && (
          <div className="mt-2">
            <Banner tone="warning" action={can("apps.manage") && (
              <Link to="/store/$handle/settings/apps/install" params={{ handle }} search={{ client_id: a.client_id }}><Button size="sm">{t("papp.review_update")}</Button></Link>
            )}>
              {t("papp.update_body", { version: a.update.version, scopes: a.update.new_scopes.join(", ") || "—" })}
            </Banner>
          </div>
        )}
        <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-[13px]">
          {a.embedded && a.app_url && <Link to="/store/$handle/apps/x/$appId" params={{ handle, appId: a.id }} className={link}>{t("papp.open")}</Link>}
          {!a.embedded && a.app_url && <a href={a.app_url} target="_blank" rel="noopener noreferrer" className={link}>{t("papp.open")}</a>}
          {a.links.map((l) => (
            <Link key={l.path} to="/store/$handle/apps/x/$appId" params={{ handle, appId: a.id }} search={{ path: l.path }} className={link}>{l.label}</Link>
          ))}
          {a.embeds.length > 0 && can("online_store.themes.customize") && <button type="button" className={link} onClick={onEmbeds}>{t("papp.embeds", { count: a.embeds.length })}</button>}
          {(a.functions ?? []).length > 0 && can("apps.manage") && <button type="button" className={link} onClick={onFunctions}>{t("papp.functions", { count: a.functions.length })}</button>}
          {(a.checkout_extensions ?? []).length > 0 && can("apps.manage") && (
            <button type="button" className={link} onClick={() => onExtensions("checkout-extensions")}>{t("papp.checkout_ui", { count: a.checkout_extensions.length })}</button>
          )}
          {(a.pixels ?? []).length > 0 && can("apps.manage") && (
            <button type="button" className={link} onClick={() => onExtensions("pixels")}>{t("papp.pixels", { count: a.pixels.length })}</button>
          )}
          {a.blocks.length > 0 && can("online_store.themes.customize") && (
            <Link to="/store/$handle/storefront/themes" params={{ handle }} className={link}>{t("papp.blocks", { count: a.blocks.length })}</Link>
          )}
          {onCharges && <button type="button" className={link} onClick={onCharges}>{t("alist.charges")}</button>}
          {onRemove && <button type="button" className="font-medium text-ink-muted hover:text-danger hover:underline" onClick={onRemove}>{t("astore.uninstall")}</button>}
        </div>
      </div>
    </li>
  );
}

function UninstallPartner({ a, onClose }: { a: PartnerApp; onClose: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const m = useUninstallPartnerApp();
  return (
    <Modal open size="sm" title={t("astore.uninstall_title", { name: a.name })} onClose={onClose}
      footer={<>
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="critical" loading={m.isPending} onClick={() => m.mutate(a.id, {
          onSuccess: () => { toast(t("astore.uninstalled", { name: a.name })); onClose(); }, onError: (e) => toast((e as Error).message, true) })}>
          {t("astore.uninstall")}
        </Button>
      </>}>
      <p className="text-sm text-ink-muted">{t("papp.uninstall_body", { name: a.name })}</p>
    </Modal>
  );
}

// EmbedsModal switches the app's embeds on or off, with their settings.
function EmbedsModal({ a, onClose }: { a: PartnerApp; onClose: () => void }) {
  const { t } = useI18n();
  return (
    <Modal open title={t("papp.embeds_title", { name: a.name })} onClose={onClose}>
      <p className="mb-4 text-sm text-ink-muted">{t("papp.embeds_hint")}</p>
      <ul className="space-y-3">{a.embeds.map((e) => <EmbedRow key={e.handle} app={a.id} e={e} />)}</ul>
    </Modal>
  );
}

function EmbedRow({ app, e }: { app: string; e: AppEmbed }) {
  const { t } = useI18n();
  const toast = useToast();
  const m = useSetEmbed(app);
  const [values, setValues] = useState<Record<string, unknown>>(e.settings);
  const fields = e.schema.filter((s) => s.id && ["text", "textarea", "checkbox", "select", "color", "number", "range", "url"].includes(s.type));
  const save = (enabled: boolean, settings = values) =>
    m.mutate({ handle: e.handle, enabled, settings }, { onSuccess: () => toast(t("papp.embed_saved")), onError: (err) => toast((err as Error).message, true) });
  return (
    <li className="rounded-lg border border-line p-3">
      <label className="flex items-center justify-between gap-3">
        <span>
          <span className="block text-sm font-medium text-ink">{e.name}</span>
          <span className="block text-xs text-ink-subtle">{t(e.target === "head" ? "papp.embed_head" : "papp.embed_body")}</span>
        </span>
        <input type="checkbox" className="size-4 accent-brand" checked={e.enabled} disabled={m.isPending} onChange={(ev) => save(ev.target.checked)} />
      </label>
      {fields.length > 0 && (
        <div className="mt-3 space-y-3 border-t border-line pt-3">
          {fields.map((f) => <EmbedField key={f.id} f={f} value={values[f.id!] ?? f.default} onChange={(v) => setValues({ ...values, [f.id!]: v })} />)}
          <div className="flex justify-end"><Button size="sm" loading={m.isPending} onClick={() => save(e.enabled)}>{t("common.save")}</Button></div>
        </div>
      )}
    </li>
  );
}

// FunctionsModal switches the app's checkout functions on or off, with
// their settings and the order they run in.
function FunctionsModal({ a, onClose }: { a: PartnerApp; onClose: () => void }) {
  const { t } = useI18n();
  return (
    <Modal open title={t("papp.functions_title", { name: a.name })} onClose={onClose}>
      <p className="mb-4 text-sm text-ink-muted">{t("papp.functions_hint")}</p>
      <ul className="space-y-3">{a.functions.map((f) => <FunctionRow key={f.handle} app={a.id} f={f} />)}</ul>
    </Modal>
  );
}

const targetKeys: Record<string, Key> = {
  "cart.discounts": "papp.target.discounts", "cart.validation": "papp.target.validation", "cart.transform": "papp.target.transform",
  "delivery.customization": "papp.target.delivery", "payment.customization": "papp.target.payment", "fulfillment.constraints": "papp.target.fulfillment",
};

function FunctionRow({ app, f }: { app: string; f: AppFunction }) {
  const { t } = useI18n();
  const toast = useToast();
  const m = useSetFunction(app);
  const [values, setValues] = useState<Record<string, unknown>>(f.settings);
  const [priority, setPriority] = useState(f.priority);
  const fields = f.schema.filter((s) => s.id && ["text", "textarea", "checkbox", "select", "color", "number", "range", "url"].includes(s.type));
  const save = (enabled: boolean) =>
    m.mutate({ handle: f.handle, enabled, settings: values, priority }, { onSuccess: () => toast(t("papp.function_saved")), onError: (err) => toast((err as Error).message, true) });
  return (
    <li className="rounded-lg border border-line p-3">
      <label className="flex items-center justify-between gap-3">
        <span className="min-w-0">
          <span className="block text-sm font-medium text-ink">{f.name}</span>
          <span className="block text-xs text-ink-subtle">{targetKeys[f.target] ? t(targetKeys[f.target]) : f.target}{f.on_error === "block" ? " · " + t("papp.blocks_on_error") : ""}</span>
          {f.description && <span className="mt-1 block text-[13px] text-ink-muted">{f.description}</span>}
        </span>
        <input type="checkbox" className="size-4 shrink-0 accent-brand" checked={f.enabled} disabled={m.isPending} onChange={(ev) => save(ev.target.checked)} />
      </label>
      <div className="mt-3 space-y-3 border-t border-line pt-3">
        {fields.map((s) => <EmbedField key={s.id} f={s} value={values[s.id!] ?? s.default} onChange={(v) => setValues({ ...values, [s.id!]: v })} />)}
        <label className="block">
          <span className="mb-1 block text-[13px] font-medium text-ink">{t("papp.priority")}</span>
          <Input type="number" min={-1000} max={1000} value={String(priority)} onChange={(e) => setPriority(Number(e.target.value) || 0)} />
          <span className="mt-1 block text-xs text-ink-subtle">{t("papp.priority_hint")}</span>
        </label>
        <div className="flex justify-end"><Button size="sm" loading={m.isPending} onClick={() => save(f.enabled)}>{t("common.save")}</Button></div>
      </div>
    </li>
  );
}

// ExtensionsModal switches the app's checkout extensions or pixels on or
// off, with their settings.
function ExtensionsModal({ a, kind, onClose }: { a: PartnerApp; kind: "checkout-extensions" | "pixels"; onClose: () => void }) {
  const { t } = useI18n();
  const list = kind === "pixels" ? a.pixels : a.checkout_extensions;
  return (
    <Modal open title={t(kind === "pixels" ? "papp.pixels_title" : "papp.checkout_ui_title", { name: a.name })} onClose={onClose}>
      <p className="mb-4 text-sm text-ink-muted">{t(kind === "pixels" ? "papp.pixels_hint" : "papp.checkout_ui_hint")}</p>
      <ul className="space-y-3">{list.map((x) => <ExtensionRow key={x.handle} app={a.id} kind={kind} x={x} />)}</ul>
    </Modal>
  );
}

const uiTargetKeys: Record<string, Key> = {
  "checkout.contact.before": "papp.ui_target.contact", "checkout.shipping_options.after": "papp.ui_target.shipping",
  "checkout.summary": "papp.ui_target.summary", thank_you: "papp.ui_target.thank_you", order_status: "papp.ui_target.order_status",
};

function ExtensionRow({ app, kind, x }: { app: string; kind: "checkout-extensions" | "pixels"; x: AppExtension }) {
  const { t } = useI18n();
  const toast = useToast();
  const m = useSetExtension(app, kind);
  const [values, setValues] = useState<Record<string, unknown>>(x.settings);
  const fields = x.schema.filter((s) => s.id && ["text", "textarea", "checkbox", "select", "color", "number", "range", "url"].includes(s.type));
  const save = (enabled: boolean) =>
    m.mutate({ handle: x.handle, enabled, settings: values }, { onSuccess: () => toast(t("papp.extension_saved")), onError: (err) => toast((err as Error).message, true) });
  const meta = kind === "pixels"
    ? (x.purposes ?? []).map((p) => t(p === "marketing" ? "papp.purpose_marketing" : "papp.purpose_analytics")).join(" · ")
    : [x.target && uiTargetKeys[x.target] ? t(uiTargetKeys[x.target]) : x.target, x.network_access ? t("papp.network_access") : ""].filter(Boolean).join(" · ");
  return (
    <li className="rounded-lg border border-line p-3">
      <label className="flex items-center justify-between gap-3">
        <span className="min-w-0">
          <span className="block text-sm font-medium text-ink">{x.name}</span>
          {meta && <span className="block text-xs text-ink-subtle">{meta}</span>}
          {x.description && <span className="mt-1 block text-[13px] text-ink-muted">{x.description}</span>}
        </span>
        <input type="checkbox" className="size-4 shrink-0 accent-brand" checked={x.enabled} disabled={m.isPending} onChange={(ev) => save(ev.target.checked)} />
      </label>
      {fields.length > 0 && (
        <div className="mt-3 space-y-3 border-t border-line pt-3">
          {fields.map((s) => <EmbedField key={s.id} f={s} value={values[s.id!] ?? s.default} onChange={(v) => setValues({ ...values, [s.id!]: v })} />)}
          <div className="flex justify-end"><Button size="sm" loading={m.isPending} onClick={() => save(x.enabled)}>{t("common.save")}</Button></div>
        </div>
      )}
    </li>
  );
}

function EmbedField({ f, value, onChange }: { f: EmbedSetting; value: unknown; onChange: (v: unknown) => void }) {
  const label = <span className="mb-1 block text-[13px] font-medium text-ink">{f.label ?? f.id}</span>;
  switch (f.type) {
    case "checkbox":
      return <label className="flex items-center gap-2 text-[13px] text-ink"><input type="checkbox" className="size-4 accent-brand" checked={!!value} onChange={(e) => onChange(e.target.checked)} />{f.label ?? f.id}</label>;
    case "select":
      return (
        <label className="block">{label}
          <select className="h-9 w-full rounded-lg border border-line bg-surface px-2 text-sm" value={String(value ?? "")} onChange={(e) => onChange(e.target.value)}>
            {(f.options ?? []).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
          </select>
        </label>
      );
    case "number":
    case "range":
      return <label className="block">{label}<Input type="number" min={f.min} max={f.max} step={f.step} value={value === undefined ? "" : String(value)} onChange={(e) => onChange(e.target.value === "" ? undefined : Number(e.target.value))} /></label>;
    case "color":
      return <label className="block">{label}<input type="color" className="h-9 w-16 rounded border border-line" value={String(value ?? "#000000")} onChange={(e) => onChange(e.target.value)} /></label>;
    case "textarea":
      return <label className="block">{label}<textarea className="w-full rounded-lg border border-line p-2 text-sm" rows={3} value={String(value ?? "")} onChange={(e) => onChange(e.target.value)} /></label>;
    default:
      return <label className="block">{label}<Input value={String(value ?? "")} onChange={(e) => onChange(e.target.value)} /></label>;
  }
}
