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
    email: "info@sooquna.com",
    /** WhatsApp number in international format, e.g. "+97455555555"; "" hides it. */
    whatsapp: "" as string,
  },
  company: {
    legalName: "Sooquna",
    /** Registered address and commercial registration (CR) number; "" hides the line. */
    address: "" as string,
    registration: "" as string,
  },
  /** Social profiles, e.g. { instagram: "https://instagram.com/sooquna" }. Empty: none shown. */
  social: {} as Record<string, string>,
} as const;
