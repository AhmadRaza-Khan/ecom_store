// The installable admin (specs-v2/44): the "new version" prompt, the install
// banner on phones, and push notifications on this device.
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Download, Share, Smartphone, X } from "lucide-react";
import { api, storePath } from "../lib/api";
import { useI18n } from "../lib/i18n";
import { applyUpdate, canPromptInstall, currentSubscription, disablePush, enablePush, isIOS, isStandalone, onInstallable, onUpdate,
  promptInstall, pushSupported, updateWaiting, type PushConfig } from "../lib/pwa";
import { Banner, Button, Modal, Skeleton, Switch, useToast } from "./ui";
import type { Key } from "../locales/en";

// UpdatePrompt: a new admin version is ready.
export function UpdatePrompt() {
  const { t } = useI18n();
  const [ready, setReady] = useState(updateWaiting());
  useEffect(() => onUpdate(() => setReady(true)), []);
  if (!ready) return null;
  return (
    <div role="status" className="fixed inset-x-3 bottom-3 z-50 mx-auto flex max-w-md items-center gap-3 rounded-xl bg-ink px-4 py-3 text-sm text-white shadow-pop sm:inset-x-auto sm:end-4">
      <span className="flex-1">{t("pwa.update")}</span>
      <button type="button" className="font-semibold underline" onClick={applyUpdate}>{t("pwa.reload")}</button>
    </div>
  );
}

const DISMISS = "sooquna.install_dismissed";

// InstallBanner: on phones, until installed or dismissed.
export function InstallBanner() {
  const { t } = useI18n();
  const [, force] = useState(0);
  useEffect(() => onInstallable(() => force((n) => n + 1)), []);
  let dismissed = false;
  try { dismissed = localStorage.getItem(DISMISS) === "1"; } catch { /* storage off */ }
  const phone = typeof window !== "undefined" && window.matchMedia?.("(max-width: 768px)").matches;
  if (dismissed || !phone || isStandalone()) return null;
  const ios = isIOS();
  if (!ios && !canPromptInstall()) return null;
  const close = () => { try { localStorage.setItem(DISMISS, "1"); } catch { /* storage off */ } force((n) => n + 1); };
  return (
    <div className="m-3 flex items-start gap-3 rounded-xl border border-line bg-white p-3 text-sm shadow-sm">
      <img src="/icon-192.png" alt="" className="size-10 rounded-lg" />
      <div className="min-w-0 flex-1">
        <div className="font-medium">{t("pwa.install_title")}</div>
        {ios
          ? <p className="text-ink-muted">{t("pwa.install_ios_1")} <Share className="inline size-3.5 align-text-bottom" aria-label="Share" /> {t("pwa.install_ios_2")}</p>
          : <p className="text-ink-muted">{t("pwa.install_body")}</p>}
        {!ios && <Button size="sm" variant="primary" className="mt-2" onClick={() => void promptInstall().then(() => force((n) => n + 1))}><Download className="size-3.5" />{t("pwa.install")}</Button>}
      </div>
      <button type="button" aria-label={t("common.cancel")} onClick={close} className="rounded p-1 text-ink-muted hover:bg-muted"><X className="size-4" /></button>
    </div>
  );
}

// PushSettings: push on this device, per notification type.
export function PushSettings({ storeId, onClose }: { storeId: string; onClose: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const qc = useQueryClient();
  const cfg = useQuery({ queryKey: ["store", storeId, "push", "config"], queryFn: () => api<PushConfig>(storePath(storeId, "/push/config")) });
  const prefs = useQuery({ queryKey: ["store", storeId, "push", "prefs"], queryFn: () => api<{ data: { type: string; push: boolean }[] }>(storePath(storeId, "/push/prefs")).then((r) => r.data) });
  const devices = useQuery({ queryKey: ["store", storeId, "push", "devices"],
    queryFn: () => api<{ data: { id: string; platform: string; device_name: string; last_used_at: string | null }[] }>(storePath(storeId, "/push/devices")).then((r) => r.data) });
  const [on, setOn] = useState<boolean | null>(null);
  useEffect(() => { void currentSubscription().then((s) => setOn(!!s && Notification.permission === "granted")); }, []);
  const toggle = useMutation({
    mutationFn: async (v: boolean) => (v ? enablePush(storeId, cfg.data!.web_push_key) : disablePush(storeId)),
    onSuccess: (_, v) => { setOn(v); void qc.invalidateQueries({ queryKey: ["store", storeId, "push", "devices"] }); },
    onError: (e) => toast((e as Error).message === "denied" ? t("pwa.push_denied") : (e as Error).message, true),
  });
  const setPref = useMutation({
    mutationFn: (p: Record<string, boolean>) => api<{ data: { type: string; push: boolean }[] }>(storePath(storeId, "/push/prefs"), { method: "PUT", body: p }),
    onSuccess: (r) => qc.setQueryData(["store", storeId, "push", "prefs"], r.data),
  });
  const test = useMutation({
    mutationFn: () => api(storePath(storeId, "/push/test"), { method: "POST" }),
    onSuccess: () => toast(t("pwa.test_sent")),
  });
  const remove = useMutation({
    mutationFn: (id: string) => api(storePath(storeId, "/push/devices/remove"), { body: { id } }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["store", storeId, "push", "devices"] }),
  });
  const supported = pushSupported();
  const iosNeedsInstall = isIOS() && !isStandalone();
  return (
    <Modal open title={t("pwa.push_title")} onClose={onClose}>
      <div className="space-y-5 text-sm">
        {cfg.isPending ? <Skeleton /> : !cfg.data?.web_push ? <Banner tone="info">{t("pwa.push_unavailable")}</Banner>
          : iosNeedsInstall ? <Banner tone="info">{t("pwa.push_ios")}</Banner>
          : !supported ? <Banner tone="info">{t("pwa.push_unsupported")}</Banner> : (
            <div className="flex items-center justify-between gap-3 rounded-lg border border-line p-3">
              <div><div className="font-medium">{t("pwa.this_device")}</div><div className="text-xs text-ink-muted">{t("pwa.this_device_hint")}</div></div>
              <Switch checked={!!on} disabled={on === null || toggle.isPending} label={t("pwa.this_device")} onChange={(v) => toggle.mutate(v)} />
            </div>
          )}
        <div>
          <p className="mb-2 font-medium">{t("pwa.which")}</p>
          {prefs.isPending ? <Skeleton lines={4} /> : (
            <ul className="divide-y divide-line rounded-lg border border-line">
              {prefs.data?.map((p) => (
                <li key={p.type} className="flex items-center justify-between gap-3 px-3 py-2">
                  <span>{t(`pwa.type.${p.type}` as Key)}</span>
                  <Switch checked={p.push} label={t(`pwa.type.${p.type}` as Key)} onChange={(v) => setPref.mutate({ [p.type]: v })} />
                </li>
              ))}
            </ul>
          )}
        </div>
        {(devices.data?.length ?? 0) > 0 && (
          <div>
            <p className="mb-2 font-medium">{t("pwa.devices")}</p>
            <ul className="space-y-1">
              {devices.data!.map((d) => (
                <li key={d.id} className="flex items-center gap-2"><Smartphone className="size-4 text-ink-muted" />
                  <span className="flex-1">{d.device_name || d.platform}</span>
                  <button type="button" className="text-xs text-danger hover:underline" onClick={() => remove.mutate(d.id)}>{t("pwa.remove")}</button></li>
              ))}
            </ul>
            <Button size="sm" className="mt-3" loading={test.isPending} onClick={() => test.mutate()}>{t("pwa.test")}</Button>
          </div>
        )}
        <p className="text-xs text-ink-muted">{t("pwa.app_hint")}</p>
      </div>
    </Modal>
  );
}
