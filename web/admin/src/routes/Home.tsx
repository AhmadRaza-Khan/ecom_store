import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../lib/api";
import { useI18n } from "../lib/i18n";
import { meQuery, useStore, useStoreQuery } from "../lib/store";
import { Badge, Button, Card, cx, Page, Skeleton } from "../components/ui";
import type { Key } from "../locales/en";
import { NewsCard } from "../components/PlatformBanners";
import { ExploreCard, RemoveDialog, SampleBanner, useSampleData } from "../components/SampleData";
import { useState } from "react";

type Guide = { dismissed: boolean; completed: number; total: number; items: { key: string; path: string; status: "done" | "todo" | "coming_soon" }[] };

export function Home() {
  const { t } = useI18n();
  const { id, handle, summary } = useStore();
  const me = useQuery(meQuery);
  const qc = useQueryClient();
  const guide = useStoreQuery<Guide>(id, "/setup-guide");
  const dismiss = useMutation({
    mutationFn: (dismissed: boolean) => api(storePath(id!, "/setup-guide/dismiss"), { body: { dismissed } }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "/setup-guide"] }),
  });
  const s = summary.data!;
  const g = guide.data;
  const canEdit = s.me.permissions.includes("settings.general");
  const sample = useSampleData();
  const [removing, setRemoving] = useState(false);

  return (
    <Page title={t("home.greeting", { name: me.data?.name?.split(" ")[0] ?? "" })}>
      <NewsCard />
      <SampleBanner />
      <ExploreCard />
      {guide.isPending ? <Card><Skeleton /></Card> : g && !g.dismissed && g.completed < g.total ? (
        <Card title={t("home.guide")} actions={canEdit && <Button variant="plain" onClick={() => dismiss.mutate(true)}>{t("home.guide_dismiss")}</Button>}>
          <p className="mb-2 text-sm text-stone-600">{t("home.guide_progress", { done: g.completed, total: g.total })}</p>
          <div className="mb-4 h-1.5 overflow-hidden rounded-full bg-stone-200">
            <div className="h-full bg-emerald-600 transition-all" style={{ width: `${(g.completed / g.total) * 100}%` }} />
          </div>
          <ul className="divide-y divide-stone-100">
            {g.items.map((i) => (
              <li key={i.key} className="flex items-center gap-3 py-2.5">
                <span aria-hidden className={cx("flex size-5 items-center justify-center rounded-full border text-xs",
                  i.status === "done" ? "border-emerald-600 bg-emerald-600 text-white" : "border-dashed border-stone-400")}>{i.status === "done" && "✓"}</span>
                <span className={cx("flex-1 text-sm", i.status === "done" && "text-stone-500 line-through")}>{t(`home.guide.${i.key}` as Key)}</span>
                {i.status === "coming_soon" ? <Badge>{t("common.coming_soon")}</Badge> : i.status === "todo" && (
                  i.key === "remove_sample_data"
                    ? canEdit && sample.data?.present && <Button onClick={() => setRemoving(true)}>{t("sample.remove")}</Button>
                    : <Link to={`/store/$handle${i.path}`} params={{ handle }}><Button>{t("common.continue")}</Button></Link>
                )}
              </li>
            ))}
          </ul>
        </Card>
      ) : g?.dismissed && canEdit ? (
        <div><Button variant="plain" onClick={() => dismiss.mutate(false)}>{t("home.guide_show")}</Button></div>
      ) : null}

      <div className="grid gap-4 md:grid-cols-2">
        <Card title={t("home.storefront")}>
          <a href={s.storefront_url} target="_blank" rel="noreferrer" dir="ltr" className="text-sm font-medium text-blue-700 hover:underline">{s.storefront_url.replace("https://", "")}</a>
          {s.password_protected && <p className="mt-2"><Badge tone="warning">{t("home.password_protected")}</Badge></p>}
        </Card>
        <Card title={t("nav.analytics")}><p className="text-sm text-stone-600">{t("home.kpis_soon")}</p></Card>
      </div>
      {removing && sample.data && <RemoveDialog status={sample.data} onClose={() => setRemoving(false)} />}
    </Page>
  );
}

export function ComingSoon() {
  const { t } = useI18n();
  return (
    <Page title={t("common.coming_soon")}>
      <Card><p className="text-sm text-stone-600">{t("settings.other")}</p></Card>
    </Page>
  );
}
