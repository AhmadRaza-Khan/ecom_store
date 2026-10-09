import { Link, useNavigate } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Boxes } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Button, Card, EmptyState, ErrorState, Page, Skeleton } from "../../components/ui";

type MODef = { id: string; type: string; name: string; entries_count: number; updated_at?: string };

// Content > Metaobjects: one row per definition with its entry count; the
// definitions themselves are managed in Settings > Custom data (as in Shopify).
export function MetaobjectsIndex() {
  const { t, num } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const defs = useQuery({ queryKey: ["store", id, "metaobject-definitions"], enabled: !!id,
    queryFn: () => api<{ data: MODef[] }>(storePath(id!, "/metaobject-definitions")) });
  const manage = can("settings.general") && (
    <Link to="/store/$handle/settings/custom-fields" params={{ handle }}><Button>{t("content.manage_definitions")}</Button></Link>
  );
  return (
    <Page title={t("content.metaobjects")} actions={manage}>
      <Card className="overflow-hidden">
        {defs.isPending ? <Skeleton lines={4} /> : defs.isError ? <ErrorState error={defs.error} retry={() => defs.refetch()} />
          : defs.data.data.length === 0 ? (
            <EmptyState icon={<Boxes className="size-5" />} title={t("content.metaobjects_empty")} body={t("content.metaobjects_empty_body")} action={manage} />
          ) : (
            <table className="-m-5 w-[calc(100%+2.5rem)] text-sm">
              <thead className="bg-stone-50 text-xs text-stone-500">
                <tr><th className="px-5 py-2 text-start font-medium">{t("content.col.definition")}</th><th className="px-5 py-2 text-end font-medium">{t("content.col.entries")}</th></tr>
              </thead>
              <tbody className="divide-y divide-stone-100">
                {defs.data.data.map((d) => (
                  <tr key={d.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/storefront/custom-content/$type", params: { handle, type: d.type } })}>
                    <td className="px-5 py-2.5"><div className="font-medium">{d.name}</div><div className="text-xs text-stone-500" dir="ltr">{d.type}</div></td>
                    <td className="px-5 py-2.5 text-end">{num(d.entries_count)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
      </Card>
    </Page>
  );
}
