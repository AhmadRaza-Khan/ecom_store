// NEEDS NATIVE REVIEW
// Arabic accents on the English site (marketing_site.md §10a): short phrases
// set as design accents, never translations of the text around them.
export const accents = {
  heroKicker: "متجرك، بلغتك", // "your store, in your language"
  origin: "صُنع في قطر", // "made in Qatar"
  local: "من قطر، لتجّار الخليج", // "from Qatar, for Gulf merchants"
  cta: "افتح متجرك اليوم", // "open your store today"
  arabicPage: "عربي أولاً", // "Arabic first"
  partners: "شركاء سوقنا", // "Sooquna partners"
} as const;
export type Accent = keyof typeof accents;
