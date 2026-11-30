// "Run workflow" on selected orders, products or customers (specs-v2/55):
// the store's active workflows that run manually on that kind of record.
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery } from "@tanstack/react-query";
import { Play } from "lucide-react";
import { api, storePath } from "../lib/api";
import { useI18n } from "../lib/i18n";
import { useStore } from "../lib/store";
import type { Workflow } from "../lib/workflows";
import { Banner, Button, cx, Modal, Skeleton, useToast } from "./ui";
import type { Key } from "../locales/en";

export function RunWorkflowDialog({ resource, ids, onClose }: { resource: "order" | "product" | "customer"; ids: string[]; onClose: () => void }) {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const toast = useToast();
  const list = useQuery({ queryKey: ["store", id, "workflows"], enabled: !!id,
    queryFn: () => api<{ data: Workflow[] }>(storePath(id!, "/workflows")).then((r) => r.data) });
  const usable = (list.data ?? []).filter((w) => w.status === "active" && w.definition.trigger.type === "manual" && w.definition.trigger.resource === resource);
  const [pick, setPick] = useState("");
  const run = useMutation({
    mutationFn: () => api<{ run_ids: string[] }>(storePath(id!, `/workflows/${pick}/run`), { method: "POST", body: { resource, ids } }),
    onSuccess: (r) => { toast(t("flows.started_runs", { n: r.run_ids.length })); onClose(); },
  });
  return (
    <Modal open size="sm" title={t("flows.run_workflow")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!pick} loading={run.isPending} onClick={() => run.mutate()}><Play className="size-4" />{t("flows.run_on", { n: ids.length })}</Button></>}>
      {run.error && <Banner tone="critical">{run.error.message}</Banner>}
      {!list.data ? <Skeleton lines={3} /> : usable.length === 0 ? (
        <p className="text-sm text-ink-muted">{t("flows.no_manual", { what: t(`flows.resource.${resource}` as Key) })}{" "}
          <Link to="/store/$handle/workflows" params={{ handle }} className="text-brand hover:underline">{t("flows.title")}</Link></p>
      ) : (
        <div className="space-y-2">
          {usable.map((w) => (
            <label key={w.id} className={cx("flex cursor-pointer items-center gap-3 rounded-lg border p-3 text-sm", pick === w.id ? "border-brand bg-brand-tint/40" : "border-line")}>
              <input type="radio" name="workflow" checked={pick === w.id} onChange={() => setPick(w.id)} />
              <span className="font-medium">{w.name}</span>
            </label>
          ))}
        </div>
      )}
    </Modal>
  );
}
