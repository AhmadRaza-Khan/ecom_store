export type OptionValue = { value: string; swatch_color?: string | null; swatch_asset_id?: string | null };
export type ProductOption = { id?: string; name: string; values: OptionValue[] };

export type Variant = {
  id?: string; title?: string; options: string[]; sku: string; barcode: string; price: string; compare_at_price: string | null;
  cost?: string | null; taxable: boolean; tax_code: string; requires_shipping: boolean; weight: number; weight_unit: string;
  inventory_policy: string; image_media_id: string | null; hs_code: string; country_of_origin: string | null; inventory_item_id?: string | null;
  inventory_tracked?: boolean;
  // New variants only: starting stock per location (inventory quantities).
  inventory_quantities?: { location_id: string; available: number }[];
};

export type Media = {
  id: string; kind: string; asset_id?: string; external_url?: string; alt: string; position: number; url?: string; preview?: string; status?: string;
  model?: ModelInfo;
};

// A 3D model's files and what the pipeline learned about it (specs-v2/68).
export type ModelInfo = {
  glb_url: string; usdz_url?: string; usdz_asset_id?: string; poster_url?: string; vertices: number; triangles: number;
  file_size: number; optimized_size?: number; dimensions?: { x: number; y: number; z: number }; warnings: string[];
};

export type Product = {
  id: string; title: string; handle: string; body_html: string; status: string; product_type: string; vendor: string;
  category_id: string | null; template_suffix: string; seo_title: string; seo_description: string; published: boolean;
  publish_at: string | null; unpublish_at?: string | null; gift_card: boolean; tags: string[]; options: ProductOption[]; variants: Variant[]; media: Media[];
  collections: { id: string; title: string; handle: string; kind: string }[]; channels: string[]; currency: string;
  created_at: string; updated_at: string; version: number;
};

export type ProductSummary = {
  id: string; title: string; handle: string; status: string; vendor: string; product_type: string; published: boolean; tags: string[];
  image?: string; image_alt?: string; variants_count: number; price_min: string; price_max: string; updated_at: string;
  tracked_variants: number; total_inventory: number; category: { id: string; name: string; names?: Record<string, string> } | null;
};

export type Rule = { column: string; relation: string; condition: string; metafield?: string };
export type Collection = {
  id: string; kind: "manual" | "smart"; title: string; handle: string; body_html: string; image_asset_id: string | null; image_url?: string;
  sort_order: string; rules: Rule[]; disjunctive: boolean; template_suffix: string; seo_title: string; seo_description: string;
  published: boolean; products_count: number; updated_at: string; version: number;
};

export type Page<T> = { data: T[]; page_info: { has_next_page: boolean; end_cursor?: string } };

export type Category = { id: string; parent_id: string | null; level: number; name: string; full_name: string };

export type Definition = {
  id: string; owner_type: string; namespace: string; key: string; name: string; description: string; type: string;
  validations: { min?: number; max?: number; regex?: string; choices?: string[] }; pinned_position: number | null;
  storefront_access: boolean; version: number;
};
export type Metafield = { id: string; namespace: string; key: string; type: string; value: unknown };

export const metafieldTypes = [
  "single_line_text", "multi_line_text", "number_integer", "number_decimal", "boolean", "date", "date_time", "url", "color",
  "money", "weight", "dimension", "volume", "rating", "json", "file_reference", "product_reference", "variant_reference",
  "collection_reference", "metaobject_reference", "list.single_line_text", "list.product_reference", "list.collection_reference",
  "list.file_reference", "list.color", "list.url",
] as const;

// cartesian builds every option combination (variant matrix generator, specs 08 §2).
export function cartesian(options: ProductOption[]): string[][] {
  return options.reduce<string[][]>((acc, o) => acc.flatMap((combo) => o.values.map((v) => [...combo, v.value])), [[]]);
}

export const emptyVariant = (options: string[] = []): Variant => ({
  options, sku: "", barcode: "", price: "0.00", compare_at_price: null, cost: null, taxable: true, tax_code: "",
  requires_shipping: true, weight: 0, weight_unit: "kg", inventory_policy: "deny", image_media_id: null, hs_code: "", country_of_origin: null,
});

// variantInput keeps only the fields the products API accepts (the API
// rejects unknown fields, and a variant read back carries extra ones).
export function variantInput(v: Variant, canCost: boolean) {
  return {
    id: v.id, options: v.options, sku: v.sku, barcode: v.barcode, price: v.price, compare_at_price: v.compare_at_price || null,
    cost: canCost ? v.cost || null : undefined, taxable: v.taxable, tax_code: v.tax_code, requires_shipping: v.requires_shipping,
    weight: v.weight, weight_unit: v.weight_unit, inventory_policy: v.inventory_policy, image_media_id: v.image_media_id,
    hs_code: v.hs_code, country_of_origin: v.country_of_origin,
    inventory_tracked: v.id ? undefined : v.inventory_tracked, inventory_quantities: v.id ? undefined : v.inventory_quantities,
  };
}

// productInput turns a product read back from the API into a full update body.
export function productInput(p: Product, variants: Variant[], canCost: boolean) {
  return {
    title: p.title, handle: p.handle, body_html: p.body_html, status: p.status, product_type: p.product_type, vendor: p.vendor,
    category_id: p.category_id, template_suffix: p.template_suffix, seo_title: p.seo_title, seo_description: p.seo_description,
    published: p.published, publish_at: p.publish_at, gift_card: p.gift_card, tags: p.tags,
    options: p.options.map((o) => ({ name: o.name, values: o.values })), variants: variants.map((v) => variantInput(v, canCost)),
    collection_ids: p.collections.filter((c) => c.kind === "manual").map((c) => c.id), version: p.version,
  };
}
