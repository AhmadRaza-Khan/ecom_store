// NEEDS NATIVE REVIEW (the Arabic half)
// Sample store content shown inside storefront previews (theme styles, the
// editor). It's a store's own content, so each preview language has a full
// set regardless of the page's language. Night always shows in Arabic on
// the English site, to show a right-to-left storefront.
export type StoreCopy = {
  name: string;
  nav: readonly string[];
  announcement: string;
  heroEyebrow: string;
  heroTitle: string;
  heroButton: string;
  textTitle: string;
  textBody: string;
  products: readonly { name: string; price: string; badge: string }[];
};
export type Style = "sand" | "night" | "bloom";

export const storefronts: Record<"en" | "ar", Record<Style, StoreCopy>> = {
  en: {
    sand: {
      name: "Layla Abayas", nav: ["New in", "Abayas", "Gifts"], announcement: "Free delivery in Doha on orders over QAR 300",
      heroEyebrow: "New season", heroTitle: "Linen for warm evenings", heroButton: "Shop the edit",
      textTitle: "Made in Doha", textBody: "Every piece is cut and finished in our studio.",
      products: [{ name: "Linen abaya", price: "QAR 450", badge: "New" }, { name: "Crepe kimono", price: "QAR 380", badge: "" }, { name: "Silk scarf", price: "QAR 160", badge: "Pay on delivery" }],
    },
    night: {
      name: "Oud House", nav: ["Oud", "Perfume", "Gifts"], announcement: "Gift wrapping on every order",
      heroEyebrow: "Winter collection", heroTitle: "Royal oud for winter evenings", heroButton: "Shop now",
      textTitle: "Blended in Doha", textBody: "Small batches, aged in our own workshop.",
      products: [{ name: "Royal oud", price: "QAR 640", badge: "New" }, { name: "Rose musk", price: "QAR 220", badge: "" }, { name: "Bakhoor", price: "QAR 180", badge: "Pay on delivery" }],
    },
    bloom: {
      name: "Ward Beauty", nav: ["Skincare", "Makeup", "Sets"], announcement: "Free samples with every order",
      heroEyebrow: "Glow edit", heroTitle: "Soft skin, all summer", heroButton: "Shop skincare",
      textTitle: "Gentle on skin", textBody: "Formulas tested for the Gulf's heat.",
      products: [{ name: "Rose serum 30 ml", price: "QAR 190", badge: "Best seller" }, { name: "Night cream", price: "QAR 240", badge: "" }, { name: "Glow set", price: "QAR 360", badge: "Gift set" }],
    },
  },
  ar: {
    sand: {
      name: "ليلى للعبايات", nav: ["وصل حديثاً", "عبايات", "هدايا"], announcement: "توصيل مجاني في الدوحة للطلبات فوق ٣٠٠ ر.ق",
      heroEyebrow: "الموسم الجديد", heroTitle: "كتان لأمسيات الصيف", heroButton: "تسوّقي المجموعة",
      textTitle: "صُنع في الدوحة", textBody: "كل قطعة تُفصَّل وتُشطَّب في مشغلنا.",
      products: [{ name: "عباية كتان", price: "٤٥٠ ر.ق", badge: "جديد" }, { name: "كيمونو كريب", price: "٣٨٠ ر.ق", badge: "" }, { name: "شال حرير", price: "١٦٠ ر.ق", badge: "الدفع عند الاستلام" }],
    },
    night: {
      name: "بيت العود", nav: ["العود", "العطور", "الهدايا"], announcement: "تغليف هدايا مجاني لكل طلب",
      heroEyebrow: "مجموعة الشتاء", heroTitle: "عود ملكي لأمسيات الشتاء", heroButton: "تسوّق الآن",
      textTitle: "يُمزج في الدوحة", textBody: "كميات صغيرة تُعتَّق في مشغلنا.",
      products: [{ name: "عود ملكي", price: "٦٤٠ ر.ق", badge: "جديد" }, { name: "مسك الورد", price: "٢٢٠ ر.ق", badge: "" }, { name: "بخور فاخر", price: "١٨٠ ر.ق", badge: "الدفع عند الاستلام" }],
    },
    bloom: {
      name: "ورد بيوتي", nav: ["العناية بالبشرة", "المكياج", "المجموعات"], announcement: "عينات مجانية مع كل طلب",
      heroEyebrow: "إشراقة الصيف", heroTitle: "بشرة ناعمة طوال الصيف", heroButton: "تسوّقي الآن",
      textTitle: "لطيف على البشرة", textBody: "تركيبات مُختبرة لحرارة الخليج.",
      products: [{ name: "سيروم الورد ٣٠ مل", price: "١٩٠ ر.ق", badge: "الأكثر مبيعاً" }, { name: "كريم ليلي", price: "٢٤٠ ر.ق", badge: "" }, { name: "مجموعة الإشراقة", price: "٣٦٠ ر.ق", badge: "مجموعة هدايا" }],
    },
  },
};

/** The preview's language: Night shows Arabic; the rest follow the page. */
export const previewLang = (style: Style, page: "en" | "ar"): "en" | "ar" => (style === "night" ? "ar" : page);
