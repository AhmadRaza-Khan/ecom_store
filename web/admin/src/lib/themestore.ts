// The theme store (specs-v2/47 §3): types shared by the store admin and the
// partner dashboard.

export type Preset = { name: string; demo_store_id?: string; demo_url?: string };

export type Listing = {
  id: string; partner_org_id?: string; partner: string; handle: string; name: string; tagline: string; description: string;
  price_minor: number; currency: string; industries: string[]; catalog_size: "small" | "medium" | "large" | "any"; features: string[];
  presets: Preset[]; docs_url: string; support_email: string; support_url: string; status: "draft" | "listed" | "delisted";
  status_note?: string; latest_version?: string; rating: number; review_count: number; revenue_share_percent: number;
  listed_at?: string; updated_at: string; version: number; licensed: boolean; installed: boolean;
};

export type Review = {
  id: string; author: string; rating: number; body: string; partner_reply?: string; hidden?: boolean; created_at: string; updated_at: string;
};

export type VersionNote = { version: string; changelog: string; published_at: string };

export type Detail = Listing & { versions: VersionNote[]; reviews: Review[]; my_review?: Review };

export type Facets = { industries: string[]; features: string[]; catalog_sizes: string[] };

export type License = {
  id: string; listing_id: string; handle: string; name: string; price_minor: number; currency: string; invoice_id?: string;
  purchased_at: string; published_at?: string; refunded_at?: string; refundable_until?: string;
};

export type ReviewCheck = { key: string; status: "pass" | "warn" | "fail"; detail?: string };

export type Version = {
  id: string; listing_id: string; listing?: string; partner?: string; version: string; changelog: string;
  status: "pending" | "approved" | "rejected" | "withdrawn"; checks: ReviewCheck[]; review: Record<string, unknown>; review_notes: string;
  file_count: number; size_bytes: number; submitted_at: string; reviewed_at?: string;
};

export type PartnerListing = Listing & { versions: Version[]; sales: number; earned_minor: number; installs: number; pending_count: number };

export type Sale = { listing: string; amount_minor: number; currency: string; status: string; payable_after?: string; created_at: string };

// Minor units to a number for money().
export const major = (minor: number) => minor / 100;
