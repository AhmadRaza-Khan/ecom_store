// Developer apps in the App Store (specs-v2/43 §6, pass 5): public listings
// with reviews, the charges apps ask merchants to approve, and the partner
// dashboard's listing, review and earnings pages.
import { useQuery } from "@tanstack/react-query";
import { API_URL, ApiError, api, storePath } from "./api";
import { accessToken } from "./auth";
import { useStore } from "./store";
import type { AppCheck } from "./apps";

export const LISTING_CATEGORIES = [
  "marketing", "conversion", "sales_channels", "orders_shipping", "inventory", "customer_support", "store_design", "reporting", "finance",
  "localization", "productivity", "social",
] as const;

export type Plan = {
  name: string; kind: "free" | "recurring" | "one_time" | "usage"; price_minor: number; currency?: string; interval?: "month" | "year"; trial_days?: number;
  features: string[];
};
export type ListingImage = { id: string; url: string; alt: string };
export type ScopeInfo = { key: string; description: string; write: boolean };

export type AppReview = {
  id: string; app_id: string; author: string; rating: number; body: string; reply: string; replied_at?: string; hidden?: boolean;
  created_at: string; updated_at: string;
};

export type AppListing = {
  app_id: string; handle: string; name: string; developer: string; tagline: string; description: string; categories: string[]; languages: string[];
  video_url: string; support_email: string; support_url: string; privacy_url: string; docs_url: string; plans: Plan[];
  status: "draft" | "in_review" | "listed" | "rejected" | "delisted"; status_note?: string; built_for_sooquna: boolean;
  rating: number; review_count: number; installs: number; icon: ListingImage | null; screenshots: ListingImage[]; data_access: ScopeInfo[];
  free: boolean; listed_at?: string; updated_at: string; version: number;
  installed?: boolean; install_url?: string; my_review?: AppReview;
};

export type Submission = {
  id: string; app_id: string; version_id?: string; version?: string; scopes: string[]; checks: AppCheck[]; message: string;
  status: "pending" | "approved" | "rejected" | "withdrawn"; note: string; decided_by?: string; decided_at?: string; created_at: string; scopes_new: string[];
};

export type PartnerListing = AppListing & {
  reviewed_scopes: string[]; revenue_share_percent: number; distribution: string; submissions: Submission[]; checks: AppCheck[];
};

export type AppCharge = {
  id: string; app_id: string; kind: "recurring" | "usage" | "one_time"; name: string; price_minor: number; currency: string; interval?: "month" | "year";
  capped_amount_minor?: number; terms?: string; trial_days: number; test: boolean; status: "pending" | "active" | "cancelled" | "declined" | "expired";
  return_url: string; activated_at?: string; trial_ends_at?: string; cancelled_at?: string; billed_through?: string; balance_used_minor?: number;
  created_at: string;
};

export type ChargeApproval = AppCharge & { app_name: string; developer: string; listing?: string; replaces?: AppCharge; trial_used: boolean };

export type AppEarning = {
  app_id: string; app_name: string; gross_minor: number; amount_minor: number; currency: string; status: string; payable_after?: string;
  paid_out: boolean; created_at: string;
};

export type ListingFilters = { q: string; category: string; price: "" | "free" | "paid"; built: boolean; sort: "popular" | "rating" | "newest" };

// Minor units to a number for money().
export const major = (minor: number) => minor / 100;

export function useListings(f: ListingFilters) {
  const { id } = useStore();
  const q = new URLSearchParams();
  if (f.q) q.set("q", f.q);
  if (f.category) q.set("category", f.category);
  if (f.price) q.set("price", f.price);
  if (f.built) q.set("built_for_sooquna", "true");
  q.set("sort", f.sort);
  return useQuery({
    queryKey: ["store", id, "app-listings", q.toString()], enabled: !!id, staleTime: 60_000,
    queryFn: () => api<{ data: AppListing[] }>(storePath(id!, `/app-store/listings?${q}`)).then((r) => r.data),
  });
}

export function useListing(handle: string) {
  const { id } = useStore();
  return useQuery({
    queryKey: ["store", id, "app-listing", handle], enabled: !!id,
    queryFn: () => api<{ listing: AppListing; reviews: AppReview[] }>(storePath(id!, `/app-store/listings/${handle}`)),
  });
}

export function useInstalledAppCharges(app: string, enabled: boolean) {
  const { id } = useStore();
  return useQuery({
    queryKey: ["store", id, "installed-apps", app, "charges"], enabled: !!id && enabled,
    queryFn: () => api<{ data: AppCharge[] }>(storePath(id!, `/installed-apps/${app}/charges`)).then((r) => r.data),
  });
}

// uploadListingImage sends an icon or screenshot as the raw body.
export async function uploadListingImage(org: string, app: string, kind: "icon" | "screenshot", file: File, alt: string) {
  const q = new URLSearchParams({ kind, alt });
  const res = await fetch(`${API_URL}/admin/v1/partners/${org}/apps/${app}/listing/images?${q}`, {
    method: "POST", body: file, headers: { "Content-Type": file.type || "application/octet-stream", Authorization: `Bearer ${await accessToken()}` },
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, body);
  return body as ListingImage;
}
