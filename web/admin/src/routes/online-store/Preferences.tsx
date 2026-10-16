import { useEffect, useRef, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { X } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import type { Preferences } from "../../lib/content";
import { Banner, Button, Card, ErrorState, Field, fieldError, Input, Page, SaveBar, Skeleton, Textarea, useToast } from "../../components/ui";
import { CountrySelect, useCountryOptions } from "../../components/CountrySelect";

type Form = { version: number; home_title: string; home_description: string; share_image_asset_id: string | null; password_enabled: boolean;
  password: string; password_message: string; spam_protection: boolean; blocked_countries: string[]; verification_tags: Record<string, string> };
const toForm = (p: Preferences): Form => ({ version: p.version, home_title: p.home_title, home_description: p.home_description,
  share_image_asset_id: p.share_image_asset_id, password_enabled: p.password_enabled, password: "", password_message: p.password_message,
  spam_protection: p.spam_protection, blocked_countries: p.blocked_countries, verification_tags: p.verification_tags ?? {} });

const VERIFY = ["google", "bing", "meta", "pinterest", "tiktok", "yandex"] as const;

// Storefront > Preferences.
export function PreferencesPage() {
  const { t } = useI18n();
  const { id, handle, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const imageInput = useRef<HTMLInputElement>(null);
  const countries = useCountryOptions();
  const prefs = useQuery({ queryKey: ["store", id, "preferences"], enabled: !!id, queryFn: () => api<Preferences>(storePath(id!, "/online-store/preferences")) });
  const [form, setForm] = useState<Form | null>(null);
  const [base, setBase] = useState<Form | null>(null);
  const [preview, setPreview] = useState<string | undefined>();
  useEffect(() => { if (prefs.data) { setForm(toForm(prefs.data)); setBase(toForm(prefs.data)); setPreview(prefs.data.share_image_url); } }, [prefs.data]);
  const save = useMutation({
    mutationFn: () => api<Preferences>(storePath(id!, "/online-store/preferences"), { method: "PUT", body: form }),
    onSuccess: (p) => {
      toast(t("common.saved"));
      qc.setQueryData(["store", id, "preferences"], p);
      qc.invalidateQueries({ queryKey: ["store", id, "summary"] });
    },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const data = prefs.data;
  if (!data || !form || !base) return <Page title={t("prefs.title")} narrow>{prefs.isError ? <ErrorState error={prefs.error} /> : <Card><Skeleton lines={6} /></Card>}</Page>;
  const set = (patch: Partial<Form>) => setForm({ ...form, ...patch });
  const dirty = JSON.stringify(form) !== JSON.stringify(base);
  const err = save.error;
  const upload = async (file?: File) => {
    if (!file) return;
    try { const a = await uploadFile(id!, file, "library"); set({ share_image_asset_id: a.id }); setPreview(URL.createObjectURL(file)); }
    catch (e) { toast((e as Error).message, true); }
  };
  const nameOf = (c: string) => countries.find((x) => x.code === c)?.name ?? c;
  const storefront = summary.data?.storefront_url ?? "";
  const section = (title: string, hint: string, body: React.ReactNode) => (
    <div className="grid gap-4 md:grid-cols-3">
      <div><h2 className="font-semibold">{title}</h2><p className="mt-1 text-sm text-stone-600">{hint}</p></div>
      <div className="md:col-span-2">{body}</div>
    </div>
  );
  return (
    <Page title={t("prefs.title")}>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => { setForm(base); setPreview(data.share_image_url); }} />
      {err && <Banner tone="critical">{err instanceof ApiError && err.status === 409 ? t("product.conflict") : err.message}</Banner>}
      {section(t("prefs.seo"), t("prefs.seo_hint"), (
        <Card>
          <div className="space-y-4">
            <div className="rounded-lg border border-stone-200 p-3">
              <div className="text-[13px] text-stone-600" dir="ltr">{storefront.replace(/^https?:\/\//, "")}</div>
              <div className="text-lg leading-snug text-blue-800">{form.home_title || summary.data?.name}</div>
              {form.home_description && <p className="line-clamp-2 text-sm text-stone-600">{form.home_description}</p>}
            </div>
            <Field label={t("prefs.home_title")} hint={t("pages.seo_title_count", { count: form.home_title.length })} error={fieldError(err, "home_title")}>
              <Input value={form.home_title} maxLength={70} onChange={(e) => set({ home_title: e.target.value })} />
            </Field>
            <Field label={t("prefs.home_description")} hint={t("pages.seo_description_count", { count: form.home_description.length })}>
              <Textarea rows={3} maxLength={320} value={form.home_description} onChange={(e) => set({ home_description: e.target.value })} />
            </Field>
          </div>
        </Card>
      ))}
      {section(t("prefs.share_image"), t("prefs.share_image_hint"), (
        <Card>
          <input ref={imageInput} type="file" accept="image/*" hidden onChange={(e) => upload(e.target.files?.[0])} />
          {form.share_image_asset_id && preview && <img src={preview} alt="" className="mb-3 aspect-[1200/628] w-full max-w-md rounded-lg border border-stone-200 object-cover" />}
          {fieldError(err, "share_image_asset_id") && <p className="mb-2 text-xs text-red-700">{fieldError(err, "share_image_asset_id")}</p>}
          <div className="flex gap-2">
            <Button onClick={() => imageInput.current?.click()}>{t("prefs.add_image")}</Button>
            {form.share_image_asset_id && <Button variant="plain" onClick={() => set({ share_image_asset_id: null })}>{t("common.remove")}</Button>}
          </div>
        </Card>
      ))}
      {section(t("prefs.password"), t("prefs.password_hint"), (
        <Card>
          <div className="space-y-4">
            {!data.launched && <Banner tone="info" action={<Link to="/store/$handle/settings/store-status" params={{ handle }}><Button>{t("settings.status")}</Button></Link>}>{t("prefs.launch_note")}</Banner>}
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={form.password_enabled} onChange={(e) => set({ password_enabled: e.target.checked })} />{t("prefs.password_enabled")}</label>
            {form.password_enabled && (<>
              <Field label={t("prefs.password_field")} hint={data.password_set ? t("prefs.password_set") : undefined} error={fieldError(err, "password")}>
                <Input type="text" autoComplete="off" dir="ltr" value={form.password} onChange={(e) => set({ password: e.target.value })} />
              </Field>
              <Field label={t("prefs.password_message")} error={fieldError(err, "password_message")}>
                <Textarea rows={3} value={form.password_message} onChange={(e) => set({ password_message: e.target.value })} />
              </Field>
            </>)}
          </div>
        </Card>
      ))}
      {section(t("prefs.spam"), t("prefs.spam_hint"), (
        <Card>
          <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={form.spam_protection} onChange={(e) => set({ spam_protection: e.target.checked })} />{t("prefs.spam_enabled")}</label>
        </Card>
      ))}
      {section(t("prefs.verification"), t("prefs.verification_hint"), (
        <Card>
          <div className="space-y-3">
            {VERIFY.map((k) => (
              <Field key={k} label={t(`prefs.verify.${k}`)} optional error={fieldError(err, `verification_tags.${k}`)}>
                <Input dir="ltr" placeholder={t("prefs.verify_placeholder")} value={form.verification_tags[k] ?? ""}
                  onChange={(e) => set({ verification_tags: { ...form.verification_tags, [k]: e.target.value } })} />
              </Field>
            ))}
            <p className="text-[13px] text-stone-500">{t("prefs.verification_note")}</p>
          </div>
        </Card>
      ))}
      {section(t("prefs.blocked"), t("prefs.blocked_hint"), (
        <Card>
          <div className="space-y-3">
            <CountrySelect value={null} placeholder={t("prefs.add_country")} onChange={(c) => c && !form.blocked_countries.includes(c) && set({ blocked_countries: [...form.blocked_countries, c] })} />
            {fieldError(err, "blocked_countries") && <p className="text-xs text-red-700">{fieldError(err, "blocked_countries")}</p>}
            <div className="flex flex-wrap gap-1.5">
              {form.blocked_countries.map((c) => (
                <span key={c} className="inline-flex h-7 items-center gap-1 rounded-full bg-stone-100 ps-3 pe-1 text-sm">
                  {nameOf(c)}
                  <button type="button" aria-label={t("common.remove")} className="rounded-full p-1 hover:bg-stone-200" onClick={() => set({ blocked_countries: form.blocked_countries.filter((x) => x !== c) })}><X className="size-3" /></button>
                </span>
              ))}
            </div>
          </div>
        </Card>
      ))}
    </Page>
  );
}
