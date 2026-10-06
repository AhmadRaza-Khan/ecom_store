import { useInfiniteQuery } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Button, Card, Page, Skeleton } from "../../components/ui";
import { BackToSettings } from "./Settings";

type Event = { id: string; occurred_at: string; actor_type: string; actor_name: string; action: string; resource_type: string; resource_id: string; changes?: Record<string, unknown> };

export function ActivitySettings() {
  const { t, date } = useI18n();
  const { id } = useStore();
  const q = useInfiniteQuery({
    queryKey: ["store", id, "audit"],
    enabled: !!id,
    initialPageParam: "",
    queryFn: ({ pageParam }) => api<{ data: Event[]; page_info: { has_next_page: boolean; end_cursor?: string } }>(
      storePath(id!, `/audit-events?limit=50${pageParam ? `&after=${pageParam}` : ""}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const events = q.data?.pages.flatMap((p) => p.data) ?? [];
  return (
    <Page title={t("activity.title")} back={<BackToSettings />} narrow>
      <Card>
        {q.isPending ? <Skeleton lines={6} /> : events.length === 0 ? <p className="text-sm text-stone-500">{t("activity.empty")}</p> : (
          <ol className="relative space-y-4 border-s border-stone-200 ps-4">
            {events.map((e) => (
              <li key={e.id} className="text-sm">
                <span className="absolute -start-1.5 mt-1.5 size-3 rounded-full border-2 border-white bg-stone-400" aria-hidden />
                <div className="font-medium" dir="ltr">{e.action}</div>
                <div className="text-stone-600">{t("activity.by", { actor: e.actor_name || e.actor_type })} · {date(e.occurred_at, { dateStyle: "medium", timeStyle: "short" })}</div>
                {e.changes && Object.keys(e.changes).length > 0 && (
                  <pre className="mt-1 overflow-x-auto rounded bg-stone-50 p-2 text-xs" dir="ltr">{JSON.stringify(e.changes, null, 1)}</pre>
                )}
              </li>
            ))}
          </ol>
        )}
        {q.hasNextPage && <div className="mt-3 text-center"><Button onClick={() => q.fetchNextPage()} loading={q.isFetchingNextPage}>{t("activity.load_more")}</Button></div>}
      </Card>
    </Page>
  );
}
