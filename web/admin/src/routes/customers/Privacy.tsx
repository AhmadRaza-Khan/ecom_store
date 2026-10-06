import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Download, ShieldCheck } from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { PrivacyRequest } from "../../lib/customers";
import { Badge, Button, Card, confirmDialog, cx, EmptyState, Page, Skeleton, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

const tone = (s: string) => (s === "completed" ? "success" : s === "failed" ? "critical" : s === "pending" ? "warning" : "neutral") as "success";

export function PrivacyRequests() {
  const { t, relative } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [status, setStatus] = useState("pending");
  const list = useQuery({
    queryKey: ["store", id, "privacy", "all", status], enabled: !!id,
    queryFn: () => api<{ data: PrivacyRequest[] }>(storePath(id!, `/privacy-requests${status ? `?status=${status}` : ""}`)).then((r) => r.data),
    refetchInterval: (q) => (q.state.data?.some((r) => r.status === "processing") ? 3000 : false),
  });
  const resolve = useMutation({
    mutationFn: ({ r, approve }: { r: PrivacyRequest; approve: boolean }) => api(storePath(id!, `/privacy-requests/${r.id}/${approve ? "approve" : "cancel"}`), { method: "POST" }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "privacy"] }); toast(t("common.saved")); },
    onError: (e) => !isAuthPrompt(e) && toast(e.message, true),
  });
  const approve = async (r: PrivacyRequest) => {
    const erase = r.kind === "erase";
    if (await confirmDialog({ title: t(erase ? "privacy.approve_erase" : "privacy.approve_export", { name: r.customer_name ?? "" }),
      body: t(erase ? "privacy.approve_erase_body" : "privacy.approve_export_body"), confirmLabel: t("privacy.approve"), tone: erase ? "critical" : undefined })) {
      resolve.mutate({ r, approve: true });
    }
  };
  const download = async (r: PrivacyRequest) => {
    const { url } = await api<{ url: string }>(storePath(id!, `/privacy-requests/${r.id}/download`));
    location.assign(url);
  };
  return (
    <Page title={t("privacy.title")} back={<Link to="/store/$handle/customers" params={{ handle }} className="text-sm text-stone-500 hover:text-stone-900">← {t("cust.title")}</Link>}>
      <p className="text-sm text-stone-600">{t("privacy.intro")}</p>
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="flex border-b border-stone-200 px-2">
            {["pending", "processing", "completed", ""].map((s) => (
              <button key={s} onClick={() => setStatus(s)} className={cx("border-b-2 px-3 py-2.5 text-sm", status === s ? "border-stone-900 font-medium" : "border-transparent text-stone-500 hover:text-stone-900")}>
                {t(s ? (`privacy.status.${s}` as Key) : "cust.all")}
              </button>
            ))}
          </div>
          {list.isPending ? <div className="p-4"><Skeleton /></div> : !list.data?.length ? (
            <EmptyState icon={<ShieldCheck className="size-5" />} title={t("privacy.none")} />
          ) : (
            <ul className="divide-y divide-stone-100">
              {list.data.map((r) => (
                <li key={r.id} className="flex flex-wrap items-center gap-3 px-5 py-3 text-sm">
                  <div className="min-w-0 flex-1">
                    <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: r.customer_id }} className="font-medium hover:underline">{r.customer_name || t("cust.no_name")}</Link>
                    <div className="text-xs text-stone-500">{t(`privacy.kind.${r.kind}` as Key)} · {t(`privacy.source.${r.source}` as Key)} · {relative(r.requested_at)}</div>
                  </div>
                  <Badge tone={tone(r.status)}>{t(`privacy.status.${r.status}` as Key)}</Badge>
                  {r.status === "pending" && can("customers.edit") && (
                    <>
                      <Button variant="plain" onClick={() => resolve.mutate({ r, approve: false })}>{t("privacy.decline")}</Button>
                      <Button variant={r.kind === "erase" ? "critical" : "primary"} onClick={() => approve(r)}>{t("privacy.approve")}</Button>
                    </>
                  )}
                  {r.has_file && can("customers.export") && <Button onClick={() => download(r)}><Download className="size-4" />{t("export.download")}</Button>}
                </li>
              ))}
            </ul>
          )}
        </div>
      </Card>
    </Page>
  );
}
