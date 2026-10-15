import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { AccountSettings } from "../../lib/customers";
import { Card, cx, Page, SaveBar, SettingRow, SettingRows, Skeleton, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

function Choice<T extends string>({ value, options, onChange, disabled, prefix }: { value: T; options: T[]; onChange: (v: T) => void; disabled: boolean; prefix: string }) {
  const { t } = useI18n();
  return (
    <div className="space-y-2">
      {options.map((o) => (
        <label key={o} className={cx("flex cursor-pointer gap-3 rounded-lg border p-3 text-sm transition-colors", value === o ? "border-brand bg-brand-tint" : "border-stone-200 hover:border-stone-300", disabled && "cursor-default opacity-70")}>
          <input type="radio" className="mt-0.5 accent-brand" disabled={disabled} checked={value === o} onChange={() => onChange(o)} />
          <span><span className="block font-medium">{t(`${prefix}.${o}` as Key)}</span><span className="block text-stone-500">{t(`${prefix}.${o}_hint` as Key)}</span></span>
        </label>
      ))}
    </div>
  );
}

export function CustomerAccountsSettings() {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["store", id, "customer-settings"], enabled: !!id, queryFn: () => api<AccountSettings>(storePath(id!, "/customer-settings")) });
  const [f, setF] = useState<AccountSettings | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<AccountSettings>(storePath(id!, "/customer-settings"), { method: "PATCH", body: f }),
    onSuccess: (s) => { qc.setQueryData(["store", id, "customer-settings"], s); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  if (!f) return <Page title={t("settings.customer_accounts")} back={<BackToSettings />} narrow><Card><Skeleton /></Card></Page>;
  const disabled = !can("settings.general");
  return (
    <Page title={t("settings.customer_accounts")} back={<BackToSettings />} narrow>
      {!disabled && <SaveBar dirty={f.accounts !== q.data?.accounts || f.login_method !== q.data?.login_method} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(q.data!)} />}
      <Card>
        <SettingRows>
          <SettingRow group label={t("acct.accounts")}>
            <Choice value={f.accounts} options={["optional", "required", "disabled"]} onChange={(accounts) => setF({ ...f, accounts })} disabled={disabled} prefix="acct.mode" />
          </SettingRow>
          {f.accounts !== "disabled" && (
            <SettingRow group label={t("acct.login")}>
              <Choice value={f.login_method} options={["passwordless", "classic"]} onChange={(login_method) => setF({ ...f, login_method })} disabled={disabled} prefix="acct.method" />
            </SettingRow>
          )}
        </SettingRows>
      </Card>
      <p className="text-xs text-stone-500">{t("acct.theme_note")}</p>
    </Page>
  );
}
