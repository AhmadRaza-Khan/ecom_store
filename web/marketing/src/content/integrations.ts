// Payment and shipping services the platform connects to. "live" only when
// the integration ships in the platform (CLAIMS.md maps each to its code);
// Sooquna sets "coming-soon" items live when they ship.
export type IntegrationStatus = "live" | "coming-soon";
export type IntegrationKind = "payment" | "shipping" | "messaging" | "channel";

export type Integration = {
  id: string;
  name: string;
  kind: IntegrationKind;
  status: IntegrationStatus;
  /** ISO countries ("*": worldwide). */
  countries: readonly string[];
  /** Shown on the home page's local-services section. */
  local?: boolean;
  symbol: string;
};

export const integrations: readonly Integration[] = [
  { id: "skipcash", name: "SkipCash", kind: "payment", status: "live", countries: ["QA"], local: true, symbol: "SC" },
  { id: "qnb", name: "QNB", kind: "payment", status: "coming-soon", countries: ["QA"], local: true, symbol: "QN" },
  { id: "cod", name: "Cash on delivery", kind: "payment", status: "live", countries: ["*"], local: true, symbol: "CD" },
  { id: "sadad", name: "Sadad", kind: "payment", status: "live", countries: ["QA"], local: true, symbol: "SD" },
  { id: "myfatoorah", name: "MyFatoorah", kind: "payment", status: "live", countries: ["QA", "KW", "SA", "AE", "BH", "OM", "JO", "EG"], symbol: "MF" },
  { id: "tap", name: "Tap Payments", kind: "payment", status: "live", countries: ["QA", "KW", "SA", "AE", "BH", "OM", "EG", "JO"], symbol: "TP" },
  { id: "paylater", name: "PayLater", kind: "payment", status: "live", countries: ["QA"], symbol: "PL" },
  { id: "tabby", name: "Tabby", kind: "payment", status: "live", countries: ["AE", "SA"], symbol: "TB" },
  { id: "tamara", name: "Tamara", kind: "payment", status: "live", countries: ["SA", "AE", "KW", "BH", "OM"], symbol: "TM" },
  { id: "bank", name: "Bank transfer", kind: "payment", status: "live", countries: ["*"], symbol: "BT" },
  { id: "aramex", name: "Aramex", kind: "shipping", status: "live", countries: ["*"], local: true, symbol: "AX" },
  { id: "dhl", name: "DHL Express", kind: "shipping", status: "live", countries: ["*"], local: true, symbol: "DH" },
  { id: "nbox", name: "NBOX", kind: "shipping", status: "live", countries: ["QA"], local: true, symbol: "NB" },
  { id: "local", name: "Your own delivery", kind: "shipping", status: "live", countries: ["*"], local: true, symbol: "LD" },
  { id: "pickup", name: "Store pickup", kind: "shipping", status: "live", countries: ["*"], symbol: "PU" },
  { id: "snoonu", name: "Snoonu", kind: "shipping", status: "coming-soon", countries: ["QA"], symbol: "SN" },
  { id: "whatsapp", name: "WhatsApp", kind: "messaging", status: "live", countries: ["*"], symbol: "WA" },
  { id: "email", name: "Email", kind: "messaging", status: "live", countries: ["*"], symbol: "EM" },
  { id: "google", name: "Google", kind: "channel", status: "live", countries: ["*"], symbol: "G" },
  { id: "meta", name: "Meta", kind: "channel", status: "live", countries: ["*"], symbol: "M" },
  { id: "tiktok", name: "TikTok", kind: "channel", status: "live", countries: ["*"], symbol: "TT" },
  { id: "snapchat", name: "Snapchat", kind: "channel", status: "live", countries: ["*"], symbol: "SC" },
];

export const byKind = (kind: IntegrationKind) => integrations.filter((i) => i.kind === kind);
export const live = (kind: IntegrationKind) => byKind(kind).filter((i) => i.status === "live");
