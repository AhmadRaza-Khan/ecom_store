import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore, useStoreQuery } from "../../lib/store";
import { Badge, Card, Page, SettingCheck, SettingRows, Skeleton, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import { WhatsAppCard } from "./WhatsApp";
import { WhatsAppCatalogCard } from "./WhatsAppCatalog";
import { WebhooksCard } from "./Webhooks";
import type { Key } from "../../locales/en";

type Message = { id: string; type: string; channel: string; recipient: string; subject: string; status: string; error?: string; created_at: string; sent_at?: string };
const tone = (s: string) => (["sent", "delivered", "read"].includes(s) ? "success" : ["bounced", "complained", "failed"].includes(s) ? "critical" : s === "suppressed" ? "warning" : "neutral") as "success";

export function NotificationSettings() {
  const { t, date } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const settings = useStoreQuery<{ email: Record<string, boolean> }>(id, "/notifications/settings");
  const log = useStoreQuery<{ data: Message[] }>(id, "/messages");
  const toggle = useMutation({
    mutationFn: (email: Record<string, boolean>) => api(storePath(id!, "/notifications/settings"), { method: "PATCH", body: { email } }),
    onMutate: async (email) => {
      // optimistic: flip immediately, roll back on error
      const key = ["store", id, "/notifications/settings"];
      const prev = qc.getQueryData(key);
      qc.setQueryData(key, (old: { email: Record<string, boolean> }) => ({ email: { ...old.email, ...email } }));
      return { prev, key };
    },
    onError: (e, _v, ctx) => { if (ctx) qc.setQueryData(ctx.key, ctx.prev); toast(e.message, true); },
    onSuccess: () => toast(t("common.saved")),
  });
  return (
    <Page title={t("settings.notifications")} back={<BackToSettings />} narrow>
      <Card title={t("notif.store_emails")}>
        {settings.isPending ? <Skeleton /> : (
          <SettingRows>
            {Object.entries(settings.data?.email ?? {}).map(([typ, on]) => (
              <SettingCheck key={typ} label={t(`notif.type.${typ}` as Key)} checked={on} onChange={(v) => toggle.mutate({ [typ]: v })} />
            ))}
          </SettingRows>
        )}
      </Card>
      <WhatsAppCard />
      <WhatsAppCatalogCard />
      <WebhooksCard />
      <Card title={t("notif.log")}>
        {log.isPending ? <Skeleton /> : log.data?.data.length === 0 ? <p className="text-sm text-stone-500">{t("common.none")}</p> : (
          <div className="-mx-4 overflow-x-auto">
            <table className="w-full text-start text-sm">
              <tbody className="divide-y divide-stone-100">
                {log.data?.data.map((m) => (
                  <tr key={m.id}>
                    <td className="px-4 py-2"><div className="font-medium">{m.subject || t(`wa.type.${m.type}` as Key)}</div><div className="text-xs text-stone-500" dir="ltr">{m.channel === "whatsapp" ? "WhatsApp · " : ""}{m.recipient}</div></td>
                    <td className="px-4 py-2"><Badge tone={tone(m.status)}>{t(`notif.status.${m.status}` as Key)}</Badge></td>
                    <td className="whitespace-nowrap px-4 py-2 text-xs text-stone-500">{date(m.created_at, { dateStyle: "medium", timeStyle: "short" })}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </Page>
  );
}
