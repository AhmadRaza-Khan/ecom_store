import { todo } from "./todo";

// Facts the copy depends on. Each maps to code (CLAIMS.md); the check script
// compares trialDays with internal/billing (DefaultTrialDays).
export const site = {
  name: "Sooquna",
  /** Free trial length, no card needed to start (billing.StartSubscription). */
  trialDays: 14,
  /** Sooquna's cut of merchants' sales on any payment provider (specs 29 §3: default 0%). */
  transactionFeePercent: 0,
  /** The plan the pricing page recommends. */
  featuredPlan: "grow",
  /** The announcement bar (dismissible); false hides it. */
  announcement: true,
  contact: {
    email: todo("public contact email, e.g. hello@sooquna.com"),
    /** WhatsApp number in international format, e.g. "+97455555555"; "" hides it. */
    whatsapp: "" as string,
  },
  company: {
    legalName: todo("legal entity name"),
    address: todo("registered address in Qatar"),
    registration: todo("commercial registration number"),
  },
  /** Social profiles, e.g. { instagram: "https://instagram.com/sooquna" }. Empty: none shown. */
  social: {} as Record<string, string>,
} as const;
