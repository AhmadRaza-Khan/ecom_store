// Facts the copy depends on. Each maps to code (CLAIMS.md); the check script
// compares trialDays with internal/billing (DefaultTrialDays).
export const site = {
  name: "Sooquna",
  /** Free trial length, no card needed to start (billing.StartSubscription). */
  trialDays: 30,
  /** The only plan with a free trial (billing.TrialPlan): its pricing card says "Start free trial". */
  trialPlan: "basic",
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
  /** The company that operates Sooquna (named in the footer and on the About page). */
  company: {
    legalName: "Cyberboost LLC",
    /** Registered address; "" hides the line. */
    address: "" as string,
    /** Qatar Financial Centre licence number. */
    licence: "03085",
    url: "https://cyberboost.ai",
  },
  /** Social profiles, e.g. { instagram: "https://instagram.com/sooquna" }. Empty: none shown. */
  social: {} as Record<string, string>,
} as const;
