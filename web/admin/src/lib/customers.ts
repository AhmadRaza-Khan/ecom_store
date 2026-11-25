import { useQuery } from "@tanstack/react-query";
import { api, storePath } from "./api";

export type Consent = { state: "not_subscribed" | "pending" | "subscribed" | "unsubscribed"; opt_in_level: string; updated_at?: string | null };

export type Address = {
  id: string; first_name: string; last_name: string; company: string; address1: string; address2: string; city: string;
  province_code: string; zip: string; country_code: string; phone: string; extra: Record<string, string>;
  latitude?: number | null; longitude?: number | null; is_default: boolean;
};

export type Customer = {
  id: string; email: string | null; phone: string | null; first_name: string; last_name: string; display_name: string; locale: string;
  state: "enabled" | "disabled" | "invited" | "declined"; note: string; tags: string[]; tax_exempt: boolean; tax_exemptions: string[];
  email_marketing: Consent; sms_marketing: Consent; whatsapp_marketing: Consent; accepts_email_marketing: boolean; accepts_sms_marketing: boolean;
  orders_count: number; amount_spent: string; average_order_value: string; currency: string;
  first_order_at?: string | null; last_order_at?: string | null; default_address: Address | null; addresses?: Address[];
  pii_masked: boolean; erased_at?: string | null; created_at: string; updated_at: string; version: number;
};

export type Segment = {
  id: string; name: string; query: string; default_key: string | null; count: number | null; counted_at: string | null;
  created_at: string; updated_at: string; version: number;
};

export type SegmentField = {
  name: string; type: string; operators: string[]; values?: string[]; example: string; available: boolean; function?: boolean;
  label: Record<string, string>; description?: Record<string, string>;
};

export type SegmentPreview = {
  valid: boolean; error?: { position: number; message: string }; normalized?: string; count: number; total: number; sample: Customer[];
};

export type TimelineEntry = {
  id: string; kind: "event" | "comment"; verb: string; message: string; data: Record<string, unknown>;
  author: { type: string; id?: string; name: string }; created_at: string; edited_at?: string | null; editable: boolean;
};

export type AddressField = {
  key: string; label: Record<string, string>; required: boolean; pattern?: string; hint?: Record<string, string>;
  options?: { code: string; label: Record<string, string> }[];
  /** Regional fields: the word printed before the value ("Zone 56"). */
  short?: Record<string, string>;
};
/** A country's address form. `regional` lists its extra fields (zone, building…) a merchant can turn on at checkout. */
export type AddressSchema = { country: string; fields: AddressField[]; regional?: AddressField[]; format: string[] };

export type PrivacyRequest = {
  id: string; customer_id: string; customer_name?: string; kind: "export" | "erase"; status: string; source: "customer" | "merchant";
  has_file: boolean; error?: string; requested_at: string; completed_at?: string | null;
};

export type AccountSettings = { accounts: "disabled" | "optional" | "required"; login_method: "passwordless" | "classic"; version: number };

// addressBody is what the API accepts for an address (no id / is_default;
// "default" promotes it).
export function addressBody(a: Address & { default?: boolean }) {
  const { id: _id, is_default: _d, ...rest } = a;
  void _id; void _d;
  return rest;
}

export const emptyAddress = (country: string): Address => ({
  id: "", first_name: "", last_name: "", company: "", address1: "", address2: "", city: "", province_code: "", zip: "",
  country_code: country, phone: "", extra: {}, is_default: false,
});

// GCC first: most merchants sell here.
export const countries = ["QA", "SA", "AE", "KW", "BH", "OM", "EG", "JO", "LB", "IQ", "MA", "GB", "US", "FR", "DE", "IN", "PK", "TR"];

export function countryName(code: string, locale: string) {
  try {
    return new Intl.DisplayNames([locale], { type: "region" }).of(code) ?? code;
  } catch {
    return code;
  }
}

export function useAddressSchema(storeId: string | undefined, country: string) {
  return useQuery({
    queryKey: ["address-schema", country], enabled: !!storeId && /^[A-Z]{2}$/.test(country), staleTime: Infinity,
    queryFn: () => api<AddressSchema>(storePath(storeId!, `/address-schemas/${country}`)),
  });
}

export function useSegments(storeId: string | undefined) {
  return useQuery({
    queryKey: ["store", storeId, "segments"], enabled: !!storeId,
    queryFn: () => api<{ data: Segment[] }>(storePath(storeId!, "/segments")).then((r) => r.data),
  });
}

export function useSegmentFields(storeId: string | undefined) {
  return useQuery({
    queryKey: ["segment-fields"], enabled: !!storeId, staleTime: Infinity,
    queryFn: () => api<{ data: SegmentField[] }>(storePath(storeId!, "/segments/fields")).then((r) => r.data),
  });
}

/** One-line address: "Doha, Qatar" style for lists. */
export function placeOf(a: Address | null | undefined, locale: string) {
  if (!a) return "";
  return [a.city, a.country_code ? countryName(a.country_code, locale) : ""].filter(Boolean).join(", ");
}

/** Multi-line address in the country's format (schema.format with {placeholders}). */
export function addressLines(a: Address, schema: AddressSchema | undefined, locale: string): string[] {
  const province = schema?.fields.find((f) => f.key === "province_code")?.options?.find((o) => o.code === a.province_code)?.label[locale] ?? a.province_code;
  const vals: Record<string, string> = {
    name: [a.first_name, a.last_name].filter(Boolean).join(" "), company: a.company, address1: a.address1, address2: a.address2,
    city: a.city, zip: a.zip, province, country: countryName(a.country_code, locale),
  };
  // Regional values print with their label: "Zone 56".
  for (const [k, v] of Object.entries(a.extra ?? {})) {
    const f = (schema?.regional ?? schema?.fields)?.find((x) => x.key === `extra.${k}`);
    const word = f && (f.short ?? f.label);
    vals[`extra.${k}`] = word ? `${word[locale] ?? word.en} ${v}` : v;
  }
  const format = schema?.format ?? ["{name}", "{company}", "{address1}", "{address2}", "{city} {province} {zip}", "{country}"];
  return format.map((line) => line.split(", ").map((part) => {
    let filled = false;
    const s = part.replace(/\{([a-z0-9_.]+)\}/g, (_, k: string) => { if (vals[k]) filled = true; return vals[k] ?? ""; });
    return filled ? s.replace(/\s+/g, " ").trim() : "";
  }).filter(Boolean).join(", ")).filter(Boolean);
}

export const initials = (c: Pick<Customer, "first_name" | "last_name" | "display_name">) =>
  ((c.first_name?.[0] ?? "") + (c.last_name?.[0] ?? "") || c.display_name?.[0] || "?").toUpperCase();
