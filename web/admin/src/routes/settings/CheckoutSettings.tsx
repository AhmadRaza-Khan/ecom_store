import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, ImagePlus } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import { Banner, Button, Card, ErrorState, Field, fieldError, Input, Page, SaveBar, Skeleton, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

type Visibility = "hidden" | "optional" | "required";
type CheckoutSettings = {
  contact_method: "email" | "phone" | "email_or_phone"; require_login: boolean;
  company_field: Visibility; address2_field: Visibility; shipping_phone_field: Visibility; first_name_field: "optional" | "required";
  email_marketing: "hidden" | "unchecked" | "checked"; sms_marketing: "hidden" | "unchecked" | "checked";
  tipping_enabled: boolean; tip_presets: number[]; terms_checkbox: boolean; billing_same_default: boolean; order_notes: boolean;
  logo_asset_id: string | null; logo_url?: string; accent_color: string; button_radius: number; version: number;
};

// Settings > Checkout (Shopify): how buyers are contacted, which fields the
// form asks for, marketing consent, tipping, order processing and style.
export function CheckoutSettingsPage() {
  const { t } = useI18n();
  const { id, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const edit = can("settings.checkout");
  const q = useQuery({ queryKey: ["store", id, "checkout-settings"], enabled: !!id, queryFn: () => api<CheckoutSettings>(storePath(id!, "/checkout/settings")) });
  const [f, setF] = useState<CheckoutSettings | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<CheckoutSettings>(storePath(id!, "/checkout/settings"), { method: "PATCH", body: { ...f, logo_url: undefined } }),
    onSuccess: (s) => { qc.setQueryData(["store", id, "checkout-settings"], s); setF(s); toast(t("common.saved")); },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const [logoPreview, setLogoPreview] = useState<string | null>(null);
  const logoInput = useRef<HTMLInputElement>(null);

  if (q.isError) return <Page title={t("co.title")} back={<BackToSettings />}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!f) return <Page title={t("co.title")} back={<BackToSettings />} narrow><Card><Skeleton lines={6} /></Card></Page>;
  const set = <K extends keyof CheckoutSettings>(k: K, v: CheckoutSettings[K]) => setF({ ...f, [k]: v });
  const dirty = JSON.stringify({ ...f, logo_url: undefined }) !== JSON.stringify({ ...q.data, logo_url: undefined });
  const err = save.error;
  const radio = <K extends keyof CheckoutSettings>(k: K, value: CheckoutSettings[K], label: Key, hint?: Key) => (
    <label className="flex items-start gap-3 text-sm">
      <input type="radio" className="mt-0.5" checked={f[k] === value} disabled={!edit} onChange={() => set(k, value)} />
      <span><span className="font-medium">{t(label)}</span>{hint && <span className="block text-stone-600">{t(hint)}</span>}</span>
    </label>
  );
  const check = (k: "require_login" | "tipping_enabled" | "terms_checkbox" | "billing_same_default" | "order_notes", label: Key, hint?: Key) => (
    <label className="flex items-start gap-3 text-sm">
      <input type="checkbox" className="mt-0.5" checked={f[k]} disabled={!edit} onChange={(e) => set(k, e.target.checked)} />
      <span><span className="font-medium">{t(label)}</span>{hint && <span className="block text-stone-600">{t(hint)}</span>}</span>
    </label>
  );
  const visibility = (k: "company_field" | "address2_field" | "shipping_phone_field", label: Key) => (
    <div className="space-y-2">
      <div className="text-sm font-medium">{t(label)}</div>
      <div className="flex flex-wrap gap-4">
        {(["hidden", "optional", "required"] as const).map((v) => (
          <label key={v} className="flex items-center gap-2 text-sm">
            <input type="radio" checked={f[k] === v} disabled={!edit} onChange={() => set(k, v)} />{t(`co.vis.${v}` as Key)}
          </label>
        ))}
      </div>
    </div>
  );
  const marketing = (k: "email_marketing" | "sms_marketing", label: Key) => (
    <div className="space-y-2">
      <div className="text-sm font-medium">{t(label)}</div>
      <div className="flex flex-wrap gap-4">
        {(["hidden", "unchecked", "checked"] as const).map((v) => (
          <label key={v} className="flex items-center gap-2 text-sm">
            <input type="radio" checked={f[k] === v} disabled={!edit} onChange={() => set(k, v)} />{t(`co.mkt.${v}` as Key)}
          </label>
        ))}
      </div>
    </div>
  );
  const storefront = summary.data?.storefront_url;

  return (
    <Page title={t("co.title")} back={<BackToSettings />} narrow
      actions={storefront && <a href={`${storefront}/cart`} target="_blank" rel="noreferrer"><Button>{t("co.preview")}<ExternalLink className="size-3.5" /></Button></a>}>
      {edit && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(q.data!)} />}
      {err instanceof ApiError && err.errors.length > 0 && <Banner tone="critical">{err.errors[0].message}</Banner>}

      <Card title={t("co.style")}>
        <p className="-mt-2 mb-4 text-sm text-stone-600">{t("co.style_hint")}</p>
        <div className="grid gap-5 sm:grid-cols-[auto_1fr]">
          <div>
            <div className="mb-1.5 text-sm font-medium">{t("co.logo")}</div>
            <input ref={logoInput} type="file" accept="image/png,image/jpeg,image/webp,image/svg+xml" hidden onChange={async (e) => {
              const file = e.target.files?.[0];
              e.target.value = "";
              if (!file) return;
              try {
                const asset = await uploadFile(id!, file, "library");
                set("logo_asset_id", asset.id);
                setLogoPreview(URL.createObjectURL(file));
              } catch (x) { toast((x as Error).message, true); }
            }} />
            <button type="button" disabled={!edit} onClick={() => logoInput.current?.click()}
              className="flex h-20 w-44 items-center justify-center overflow-hidden rounded-lg border border-dashed border-stone-300 bg-white text-stone-500 hover:bg-stone-50">
              {logoPreview || (f.logo_asset_id && f.logo_url) ? <img src={logoPreview ?? f.logo_url} alt="" className="max-h-16 max-w-40 object-contain" />
                : <span className="flex items-center gap-2 text-sm"><ImagePlus className="size-4" />{t("co.logo_add")}</span>}
            </button>
            {f.logo_asset_id && edit && <Button variant="plain" className="mt-1" onClick={() => { set("logo_asset_id", null); setLogoPreview(null); }}>{t("common.remove")}</Button>}
          </div>
          <div className="space-y-4">
            <Field label={t("co.accent")} error={fieldError(err, "accent_color")}>
              <div className="flex items-center gap-2">
                <input type="color" value={f.accent_color} disabled={!edit} onChange={(e) => set("accent_color", e.target.value)}
                  className="h-9 w-12 cursor-pointer rounded-md border border-stone-200 bg-white p-1" aria-label={t("co.accent")} />
                <Input className="w-32" dir="ltr" value={f.accent_color} disabled={!edit} onChange={(e) => set("accent_color", e.target.value)} />
              </div>
            </Field>
            <Field label={t("co.radius", { n: f.button_radius })}>
              <input type="range" min={0} max={24} value={f.button_radius} disabled={!edit} onChange={(e) => set("button_radius", Number(e.target.value))} className="w-full accent-stone-900" />
            </Field>
            <div className="flex items-center gap-3 text-sm text-stone-600">
              {t("co.sample")}
              <span className="inline-flex h-10 items-center px-6 font-semibold text-white" style={{ background: f.accent_color, borderRadius: f.button_radius }}>{t("co.pay_now")}</span>
            </div>
          </div>
        </div>
      </Card>

      <Card title={t("co.contact")}>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{t("co.contact_hint")}</p>
        <div className="space-y-3">
          {radio("contact_method", "email_or_phone", "co.contact.either", "co.contact.either_hint")}
          {radio("contact_method", "email", "co.contact.email")}
          {radio("contact_method", "phone", "co.contact.phone", "co.contact.phone_hint")}
          <div className="border-t border-stone-200 pt-3">{check("require_login", "co.require_login", "co.require_login_hint")}</div>
        </div>
      </Card>

      <Card title={t("co.info")}>
        <div className="space-y-5">
          <div className="space-y-2">
            <div className="text-sm font-medium">{t("co.full_name")}</div>
            {radio("first_name_field", "optional", "co.name.last")}
            {radio("first_name_field", "required", "co.name.both")}
          </div>
          {visibility("company_field", "co.company")}
          {visibility("address2_field", "co.address2")}
          {visibility("shipping_phone_field", "co.shipping_phone")}
        </div>
      </Card>

      <Card title={t("co.marketing")}>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{t("co.marketing_hint")}</p>
        <div className="space-y-5">
          {marketing("email_marketing", "co.mkt.email")}
          {marketing("sms_marketing", "co.mkt.sms")}
        </div>
      </Card>

      <Card title={t("co.tipping")}>
        {check("tipping_enabled", "co.tipping_enable", "co.tipping_hint")}
        {f.tipping_enabled && (
          <div className="mt-4 grid max-w-sm grid-cols-3 gap-3">
            {f.tip_presets.map((p, i) => (
              <Field key={i} label={t("co.tip_n", { n: i + 1 })} error={i === 0 ? fieldError(err, "tip_presets") : undefined}>
                <div className="relative">
                  <Input type="number" min={1} max={100} dir="ltr" className="pe-7" value={p} disabled={!edit}
                    onChange={(e) => set("tip_presets", f.tip_presets.map((x, j) => (j === i ? Math.max(1, Math.min(100, Number(e.target.value) || 1)) : x)))} />
                  <span className="pointer-events-none absolute end-3 top-1/2 -translate-y-1/2 text-sm text-stone-500">%</span>
                </div>
              </Field>
            ))}
          </div>
        )}
      </Card>

      <Card title={t("co.processing")}>
        <div className="space-y-3">
          {check("billing_same_default", "co.billing_same")}
          {check("order_notes", "co.notes", "co.notes_hint")}
          {check("terms_checkbox", "co.terms", "co.terms_hint")}
        </div>
      </Card>
    </Page>
  );
}
