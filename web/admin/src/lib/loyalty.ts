// Rewards and referrals (specs-v2/50).
export type Reward = {
  id: string; title: string; title_ar?: string; kind: "fixed_amount" | "percentage" | "free_shipping" | "free_product"; points: number;
  value?: string; variant_id?: string | null; min_order?: string; expires_days: number; combines: boolean; enabled: boolean; min_tier?: string;
};
export type Tier = { key: string; name: string; name_ar?: string; threshold: string; multiplier: number; perks: string; perks_ar?: string; free_shipping: boolean };
export type Program = {
  enabled: boolean; name: string;
  earn: {
    points_name: string; points_name_ar: string; points_per_unit: number; rounding: "floor" | "round" | "ceil"; include_shipping: boolean; include_tax: boolean;
    release_after: "fulfilled" | "delivered"; return_days: number; signup_bonus: number; first_order_bonus: number; birthday_bonus: number; review_bonus: number;
    social: Record<string, { url: string; points: number }>;
  };
  rewards: Reward[]; tiers: Tier[]; tier_rules: { basis: "spend" | "points"; period_months: number };
  expiry: { inactive_months: number; reminder_days: number };
  referral: { enabled: boolean; friend_kind: "fixed_amount" | "percentage"; friend_value: string; friend_min_order?: string; referrer_points: number; monthly_cap: number };
  launcher: { enabled: boolean; position: "start" | "end" };
  version: number; updated_at: string | null;
};
export type Account = {
  customer_id: string; points_available: number; points_pending: number; lifetime_points: number; tier: string; tier_since: string | null;
  tier_expires_at: string | null; referral_code: string; joined_at: string | null; last_activity_at: string; created_at: string;
};
export type Member = Account & { name: string; email: string };
export type Transaction = {
  id: string; kind: "earn" | "pending" | "release" | "redeem" | "reverse" | "expire" | "adjust"; bucket: "available" | "pending"; points: number;
  source: string; order_id: string | null; reward_id?: string; reward_code?: string; note?: string; actor?: string; available_at: string | null; created_at: string;
};
export type Redeemed = { code: string; reward: string; points: number; used: boolean; expires_at: string; redeemed_at: string };
export type CustomerLoyalty = {
  enabled: boolean; account: Account | null; tier_name: string; transactions: Transaction[]; codes: Redeemed[]; referred: number; rewards: Reward[];
};
export type Overview = {
  members: number; points_available: number; points_pending: number; liability: number; currency: string; earned_30d: number; redeemed_30d: number;
  redemptions_30d: number; by_tier: Record<string, number>; referrals: Record<string, number>;
};
export type ReferralRow = {
  id: string; referrer_customer_id: string; referrer_name: string; referee_customer_id: string | null; referee_name: string; referee_order_id: string | null;
  referee_order_name?: string; status: "invited" | "ordered" | "rewarded" | "flagged" | "rejected" | "cancelled"; fraud_flags: string[]; reward_points: number;
  reward_issued_at: string | null; created_at: string;
};
export const SOCIALS = ["instagram", "tiktok", "x", "facebook", "snapchat", "youtube"] as const;
