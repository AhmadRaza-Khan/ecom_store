import { useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useInfiniteQuery } from "@tanstack/react-query";
import { BadgePercent, Gift, ShoppingBag, Tag, Truck } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Discount, DiscountType } from "../../lib/discounts";
import type { Page as PageT } from "../../lib/catalog";
import { Badge, Button, Card, EmptyState, ErrorState, Input, Modal, Page, SegmentedViews, Skeleton } from "../../components/ui";
import { FilterPill } from "../../components/FilterPill";
import { useDebounced } from "../products/ProductList";
import { summarize } from "./summary";
import type { Key } from "../../locales/en";
import { SampleBadge, useSampleIds } from "../../components/SampleData";

export const statusTone = (s: string) => (s === "active" ? "success" : s === "scheduled" ? "info" : "neutral") as "success";

const types: { type: DiscountType; icon: typeof Tag }[] = [
  { type: "product", icon: Tag }, { type: "bxgy", icon: Gift }, { type: "order", icon: ShoppingBag }, { type: "shipping", icon: Truck },
];

export function CreateDiscountModal({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { handle } = useStore();
  const navigate = useNavigate();
  return (
    <Modal open title={t("disc.select_type")} onClose={onClose}>
      <ul className="-mx-5 divide-y divide-line border-y border-stone-100">
        {types.map(({ type, icon: Icon }) => (
          <li key={type}>
            <button type="button" className="flex w-full items-center gap-3 px-5 py-3.5 text-start hover:bg-stone-50"
              onClick={() => navigate({ to: "/store/$handle/discounts/$discountId", params: { handle, discountId: "new" }, search: { type } })}>
              <span className="flex size-9 shrink-0 items-center justify-center rounded-lg border border-stone-200 text-stone-600"><Icon className="size-4" /></span>
              <span className="min-w-0 flex-1"><span className="block text-sm font-medium">{t(`disc.type.${type}` as Key)}</span>
                <span className="block text-xs text-stone-500">{t(`disc.type_hint.${type}` as Key)}</span></span>
            </button>
          </li>
        ))}
      </ul>
    </Modal>
  );
}

export function DiscountList() {
  const { t, num, money, date } = useI18n();
  const { id, handle, can } = useStore();
  const sampleIds = useSampleIds("discount");
  const navigate = useNavigate();
  const [status, setStatus] = useState("");
  const [method, setMethod] = useState("");
  const [type, setType] = useState("");
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const [creating, setCreating] = useState(false);
  const filter = { status, method, type, q };
  const list = useInfiniteQuery({
    queryKey: ["store", id, "discounts", "list", filter], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => {
      const p = new URLSearchParams({ limit: "50" });
      for (const [k, v] of Object.entries(filter)) if (v) p.set(k, v);
      if (pageParam) p.set("after", pageParam);
      return api<PageT<Discount>>(storePath(id!, `/discounts?${p}`));
    },
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const filtered = !!(status || method || type || q);
  const create = can("discounts.manage") && <Button variant="primary" onClick={() => setCreating(true)}>{t("disc.create")}</Button>;

  if (list.isSuccess && rows.length === 0 && !filtered) {
    return (
      <Page title={t("disc.title")} actions={create}>
        <Card><EmptyState icon={<BadgePercent className="size-5" />} title={t("disc.empty_title")} body={t("disc.empty_body")} action={create} /></Card>
        {creating && <CreateDiscountModal onClose={() => setCreating(false)} />}
      </Page>
    );
  }
  return (
    <Page title={t("disc.title")} actions={create}>
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="space-y-3 border-b border-line p-4">
            <SegmentedViews label={t("disc.title")} value={status} onChange={setStatus}
              items={["", "active", "scheduled", "expired"].map((s) => ({ value: s, label: t(s ? (`disc.status.${s}` as Key) : "cust.all") }))} />
            <div className="flex flex-wrap items-center gap-2">
              <Input type="search" className="min-w-48 flex-1" placeholder={t("disc.search")} aria-label={t("disc.search")} value={search} onChange={(e) => setSearch(e.target.value)} />
              <FilterPill label={t("disc.filter.method")} value={method} onChange={setMethod} searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")}
                options={["code", "automatic"].map((v) => ({ value: v, label: t(`disc.method.${v}` as Key) }))} />
              <FilterPill label={t("disc.filter.type")} value={type} onChange={setType} searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")}
                options={types.map(({ type: v }) => ({ value: v, label: t(`disc.type.${v}` as Key) }))} />
            </div>
          </div>
          {list.isPending ? <div className="p-4"><Skeleton lines={5} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : rows.length === 0 ? (
            <p className="p-8 text-center text-sm text-stone-500">{t("disc.none_match")}</p>
          ) : (
            <div className="overflow-x-auto"><table className="data-table w-full text-sm">
              <thead className="hidden bg-stone-50 text-xs text-stone-500 md:table-header-group"><tr>
                <th className="px-4 py-2 text-start font-medium">{t("disc.col.title")}</th>
                <th className="px-3 py-2 text-start font-medium">{t("disc.col.status")}</th>
                <th className="px-3 py-2 text-start font-medium">{t("disc.col.method")}</th>
                <th className="px-3 py-2 text-start font-medium">{t("disc.col.type")}</th>
                <th className="px-3 py-2 text-start font-medium">{t("disc.col.combinations")}</th>
                <th className="px-4 py-2 text-end font-medium">{t("disc.col.used")}</th>
              </tr></thead>
              <tbody className="divide-y divide-line">
                {rows.map((d) => {
                  const combos = (["product", "order", "shipping"] as const).filter((k) => d.combines_with[k]);
                  return (
                    <tr key={d.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/discounts/$discountId", params: { handle, discountId: d.id } })}>
                      <td className="px-4 py-2.5">
                        <div className="font-medium">{d.method === "code" ? d.code || d.title : d.title}
                          {d.codes_count > 1 && <span className="ms-2 text-xs font-normal text-stone-500">{t("disc.more_codes", { n: num(d.codes_count - 1) })}</span>}
                          {sampleIds.has(d.id) && <span className="ms-2"><SampleBadge show /></span>}</div>
                        <div className="truncate text-xs text-stone-500">{summarize(d, t, money, (x) => date(x)).slice(0, 2).join(" · ")}</div>
                      </td>
                      <td className="hidden px-3 py-2.5 md:table-cell"><Badge tone={statusTone(d.status)}>{t(`disc.status.${d.status}` as Key)}</Badge></td>
                      <td className="hidden px-3 py-2.5 text-stone-600 md:table-cell">{t(`disc.method.${d.method}` as Key)}</td>
                      <td className="hidden px-3 py-2.5 text-stone-600 md:table-cell">{t(`disc.type.${d.type}` as Key)}</td>
                      <td className="hidden px-3 py-2.5 text-stone-600 md:table-cell">{combos.length ? combos.map((k) => t(`dsum.class.${k}` as Key)).join(", ") : "—"}</td>
                      <td className="num px-4 py-2.5">{num(d.usage_count)}{d.usage_limit ? ` / ${num(d.usage_limit)}` : ""}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table></div>
          )}
          {list.hasNextPage && <div className="border-t border-stone-200 p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
        </div>
      </Card>
      {creating && <CreateDiscountModal onClose={() => setCreating(false)} />}
    </Page>
  );
}
