import { useQuery } from "@tanstack/react-query";
import { api, storePath } from "./api";

export type Level = {
  inventory_item_id: string; location_id: string; available: number; committed: number; reserved: number; incoming: number;
  damaged: number; safety_stock: number; quality_control: number; on_hand: number;
};

export type InvRow = Level & {
  variant_id: string; product_id: string; product_title: string; variant_title: string; sku: string; barcode: string;
  image?: string; tracked: boolean; inventory_policy: string; low_stock_threshold: number;
};

export type LocationAddress = {
  address1: string; address2: string; city: string; province_code: string; zip: string; country_code: string; extra: Record<string, string>;
};

export type Location = {
  id: string; name: string; address: LocationAddress; stocked_items: number; on_hand: number;
  phone: string; fulfils_online_orders: boolean; pickup_enabled: boolean; pickup_instructions: string; pickup_ready_time: string;
  is_active: boolean; position: number; version: number;
};

export type DocLine = {
  id: string; inventory_item_id: string; product_title: string; variant_title: string; sku: string; barcode: string;
  qty: number; received_qty: number; rejected_qty: number; cost?: string;
};

export const variantLabel = (product: string, variant: string) => (variant && variant !== "Default Title" ? `${product} — ${variant}` : product);

export const unavailable = (l: Level) => l.committed + l.reserved + l.damaged + l.safety_stock + l.quality_control;

export function useLocations(storeId?: string) {
  return useQuery({
    queryKey: ["store", storeId, "locations"],
    enabled: !!storeId,
    queryFn: () => api<{ data: Location[] }>(storePath(storeId!, "/locations")).then((r) => r.data),
    staleTime: 60_000,
  });
}
