// Marketing (specs 27): campaigns, automations, feeds, SEO tools.
export type BlockType = "header" | "heading" | "text" | "image" | "button" | "products" | "discount" | "divider" | "social" | "spacer";
export type Block = {
  type: BlockType; text?: string; url?: string; asset_id?: string; image?: string; alt?: string; align?: "start" | "center";
  product_ids?: string[]; columns?: number; code?: string; links?: Record<string, string>;
  // admin only: picked product titles, image thumbnail (not sent)
  _products?: { id: string; title: string }[]; _thumb?: string;
};
export type Content = { blocks: Block[]; style: { accent?: string; background?: string } };

export const BLOCK_TYPES: BlockType[] = ["header", "heading", "text", "image", "button", "products", "discount", "divider", "social", "spacer"];
export const SOCIAL = ["instagram", "facebook", "x", "tiktok", "snapchat", "youtube", "whatsapp", "linkedin", "pinterest"] as const;
export const MERGE_TAGS = ["first_name", "last_name", "store", "discount_code", "shop_url"] as const;

// clean drops admin-only fields before saving.
export function cleanContent(c: Content): Content {
  return { style: c.style ?? {}, blocks: c.blocks.map(({ _products, _thumb, ...b }) => b) };
}

export type CampaignStats = {
  recipients: number; sent: number; queued: number; failed: number; suppressed: number; opened: number; clicked: number; unsubscribed: number;
  orders: number; sales: number;
};
export type Campaign = {
  id: string; name: string; subject: string; preheader: string; content: Content; locale: string; segment_id: string | null; segment_name?: string;
  exclude_recent_days: number; status: "draft" | "scheduled" | "sending" | "sent" | "cancelled"; scheduled_at: string | null; sent_at: string | null;
  error?: string; stats: CampaignStats; created_by: string; created_at: string; updated_at: string; version: number;
};

export type Trigger = { type: string; days?: number };
export type Step = {
  type: "wait" | "condition" | "send_email" | "add_tag" | "issue_discount" | "notify_staff";
  hours?: number; condition?: string; value?: string; subject?: string; preheader?: string; content?: Content; percent?: number; days?: number; title?: string;
};
export type Flow = {
  id: string; name: string; recipe: string; status: "draft" | "active" | "paused"; trigger: Trigger; steps: Step[];
  stats: { runs: number; active: number; sent: number; opened: number; clicked: number; orders: number; sales: number };
  created_at: string; updated_at: string; version: number;
};
export type Recipe = { key: string; name: string; description: string; trigger: Trigger; steps: Step[] };

export const TRIGGERS = ["customer_subscribed", "first_order", "order_placed", "order_fulfilled", "win_back", "birthday"] as const;
export const STEP_TYPES = ["wait", "condition", "send_email", "add_tag", "issue_discount", "notify_staff"] as const;
export const CONDITIONS = ["not_ordered_since_start", "ordered_since_start", "is_subscribed", "orders_count_gte", "total_spent_gte", "has_tag", "not_has_tag"] as const;

export type Feed = {
  id: string; channel: "google" | "meta" | "tiktok" | "snapchat"; name: string; locale: string; country: string;
  settings: { include_out_of_stock: boolean; brand_fallback: string }; url: string; tsv_url: string; reviews_url?: string; last_built_at: string | null; last_items: number; created_at: string;
};
export type FeedReport = { items: number; ready: number; counts: Record<string, number>; samples: { product_id: string; variant_id: string; title: string; issues: string[] }[] };

export type Audience = { count: number; subscribed: number; limit: number; used: number };
