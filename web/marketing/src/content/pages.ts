import type { IconName } from "../lib/icons";

// Page structure (slugs, icons, pictures, mockups). The words are in
// src/i18n/{en,ar}.ts under the same slugs.

export const featureSlugs = ["online-store", "checkout-payments", "orders-delivery", "products-inventory", "customers-marketing", "analytics", "arabic"] as const;
export type FeatureSlug = (typeof featureSlugs)[number];

export type Mock = "editor" | "checkout" | "orders" | "inventory" | "customers" | "dashboard" | "arabic";
export type Picture = "fashion" | "beauty" | "home" | "retail" | "editorial";

export const features: Record<FeatureSlug, { icon: IconName; mock: Mock; picture?: Picture; related: FeatureSlug[]; group: "sell" | "run" | "grow" }> = {
  "online-store": { icon: "store", mock: "editor", picture: "fashion", related: ["arabic", "checkout-payments", "customers-marketing"], group: "sell" },
  "checkout-payments": { icon: "credit-card", mock: "checkout", related: ["orders-delivery", "customers-marketing", "online-store"], group: "sell" },
  arabic: { icon: "languages", mock: "arabic", related: ["online-store", "checkout-payments", "orders-delivery"], group: "sell" },
  "orders-delivery": { icon: "package", mock: "orders", picture: "retail", related: ["checkout-payments", "products-inventory", "analytics"], group: "run" },
  "products-inventory": { icon: "boxes", mock: "inventory", picture: "home", related: ["orders-delivery", "online-store", "analytics"], group: "run" },
  "customers-marketing": { icon: "users", mock: "customers", picture: "beauty", related: ["analytics", "checkout-payments", "online-store"], group: "grow" },
  analytics: { icon: "chart", mock: "dashboard", related: ["customers-marketing", "orders-delivery", "products-inventory"], group: "grow" },
};

export const audienceSlugs = ["new-sellers", "retail-brands", "fashion-abaya", "beauty-fragrance"] as const;
export type AudienceSlug = (typeof audienceSlugs)[number];

export const audiences: Record<AudienceSlug, { icon: IconName; picture: Picture; features: FeatureSlug[] }> = {
  "new-sellers": { icon: "message", picture: "editorial", features: ["online-store", "checkout-payments", "orders-delivery"] },
  "retail-brands": { icon: "store", picture: "retail", features: ["products-inventory", "orders-delivery", "analytics"] },
  "fashion-abaya": { icon: "shirt", picture: "fashion", features: ["online-store", "products-inventory", "customers-marketing"] },
  "beauty-fragrance": { icon: "sparkles", picture: "beauty", features: ["customers-marketing", "checkout-payments", "online-store"] },
};

export const legalSlugs = ["terms", "privacy", "acceptable-use", "dpa", "cookies", "security"] as const;
export type LegalSlug = (typeof legalSlugs)[number];
