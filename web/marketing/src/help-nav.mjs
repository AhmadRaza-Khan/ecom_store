// The merchant help center (specs-v2/59) at /help and /ar/help: its
// sections and articles, in order. One list for the sidebar
// (astro.config.mjs), the help home, the admin's help index
// (src/pages/help-index.json.ts) and the content check
// (scripts/check-content.mjs: every article here exists, in English, and in
// Arabic when `ar` is true; every help page is listed here).
//
// slug: the page under /help (src/content/docs/help/<slug>.mdx).
// ar: Arabic title. top: in the top 50, so it must have an Arabic copy.

/** @typedef {{ slug: string, label: string, ar: string, top?: boolean }} HelpArticle */
/** @typedef {{ id: string, label: string, ar: string, icon: string, blurb: string, blurbAr: string, articles: HelpArticle[] }} HelpSection */

/** @type {HelpSection[]} */
export const helpSections = [
  { id: "getting-started", label: "Getting started", ar: "البدء", icon: "rocket",
    blurb: "Create your store, finish the setup guide and find your way around.", blurbAr: "أنشئ متجرك وأكمل دليل الإعداد وتعرّف على لوحة التحكم.",
    articles: [
      { slug: "getting-started/create-your-store", label: "Create your store", ar: "أنشئ متجرك", top: true },
      { slug: "getting-started/setup-guide", label: "Finish the setup guide", ar: "أكمل دليل الإعداد", top: true },
      { slug: "getting-started/sample-data", label: "Try Sooquna with sample data", ar: "جرّب سوقنا ببيانات تجريبية", top: true },
      { slug: "getting-started/find-your-way", label: "Find your way around the admin", ar: "تعرّف على لوحة التحكم", top: true },
      { slug: "getting-started/phone", label: "Run your store from your phone", ar: "أدِر متجرك من هاتفك", top: true },
    ] },
  { id: "products", label: "Products", ar: "المنتجات", icon: "package",
    blurb: "Add products and variants, photos, collections and gift cards; import a catalogue.", blurbAr: "أضف المنتجات والخيارات والصور والمجموعات وبطاقات الهدايا، واستورد كتالوجك.",
    articles: [
      { slug: "products/add-a-product", label: "Add a product", ar: "أضف منتجاً", top: true },
      { slug: "products/variants", label: "Sizes, colours and other variants", ar: "المقاسات والألوان والخيارات الأخرى", top: true },
      { slug: "products/photos", label: "Product photos and videos", ar: "صور المنتجات ومقاطع الفيديو", top: true },
      { slug: "products/collections", label: "Group products into collections", ar: "نظّم المنتجات في مجموعات", top: true },
      { slug: "products/import-csv", label: "Import products from a spreadsheet", ar: "استورد المنتجات من جدول بيانات", top: true },
      { slug: "products/move-from-another-platform", label: "Move from Shopify, Salla or Zid", ar: "الانتقال من شوبيفاي أو سلة أو زد", top: true },
      { slug: "products/gift-cards", label: "Sell gift cards", ar: "بِع بطاقات الهدايا" },
      { slug: "products/bundles", label: "Bundles and build-your-own boxes", ar: "الباقات وصناديق الاختيار الحر" },
      { slug: "products/combined-listings", label: "Combined listings (product families)", ar: "القوائم المدمجة (عائلات المنتجات)" },
      { slug: "products/3d-models", label: "3D models and AR", ar: "النماذج ثلاثية الأبعاد والواقع المعزز" },
      { slug: "products/preorders", label: "Pre-orders and deposits", ar: "الطلبات المسبقة والعربون" },
      { slug: "products/digital-products", label: "Sell digital products", ar: "بيع المنتجات الرقمية" },
    ] },
  { id: "inventory", label: "Inventory", ar: "المخزون", icon: "warehouse",
    blurb: "Track stock across warehouses, count it, move it and reorder it.", blurbAr: "تابع المخزون في مستودعاتك، واجرده وانقله وأعد طلبه.",
    articles: [
      { slug: "inventory/stock-levels", label: "Track stock levels", ar: "تابع مستويات المخزون", top: true },
      { slug: "inventory/warehouses", label: "Warehouses and pickup points", ar: "المستودعات ونقاط الاستلام" },
      { slug: "inventory/counts-and-transfers", label: "Stock counts and transfers", ar: "جرد المخزون والتحويلات" },
      { slug: "inventory/purchase-orders", label: "Purchase orders", ar: "أوامر الشراء" },
    ] },
  { id: "orders", label: "Orders", ar: "الطلبات", icon: "receipt",
    blurb: "Process, fulfil and ship orders; cash on delivery, refunds, returns and manual orders.", blurbAr: "عالج الطلبات وجهّزها واشحنها، والدفع عند الاستلام والاستردادات والمرتجعات والطلبات اليدوية.",
    articles: [
      { slug: "orders/process-orders", label: "Process an order", ar: "معالجة الطلب", top: true },
      { slug: "orders/cash-on-delivery", label: "Cash on delivery", ar: "الدفع عند الاستلام", top: true },
      { slug: "orders/fulfil-and-ship", label: "Fulfil and ship orders", ar: "جهّز الطلبات واشحنها", top: true },
      { slug: "orders/refunds", label: "Refund an order", ar: "استرداد مبلغ الطلب", top: true },
      { slug: "orders/returns", label: "Returns and exchanges", ar: "المرتجعات والاستبدال", top: true },
      { slug: "orders/manual-orders", label: "Create a manual order", ar: "أنشئ طلباً يدوياً", top: true },
      { slug: "orders/recovered-carts", label: "Win back abandoned carts", ar: "استعد السلال المتروكة", top: true },
    ] },
  { id: "whatsapp", label: "WhatsApp", ar: "واتساب", icon: "message-circle",
    blurb: "Connect your WhatsApp Business number, answer chats, take orders and send broadcasts.", blurbAr: "اربط رقم واتساب للأعمال، ورُدّ على المحادثات، واستقبل الطلبات، وأرسل الرسائل الجماعية.",
    articles: [
      { slug: "whatsapp/connect", label: "Connect WhatsApp", ar: "اربط واتساب", top: true },
      { slug: "whatsapp/inbox", label: "Answer customers in the inbox", ar: "رُدّ على العملاء من صندوق الرسائل", top: true },
      { slug: "whatsapp/orders", label: "Orders from WhatsApp", ar: "الطلبات عبر واتساب", top: true },
      { slug: "whatsapp/broadcasts", label: "WhatsApp broadcasts", ar: "رسائل واتساب الجماعية", top: true },
    ] },
  { id: "customers", label: "Customers", ar: "العملاء", icon: "users",
    blurb: "Customer profiles, segments and storefront accounts.", blurbAr: "ملفات العملاء والشرائح وحسابات العملاء في المتجر.",
    articles: [
      { slug: "customers/customers", label: "Manage customers", ar: "إدارة العملاء", top: true },
      { slug: "customers/segments", label: "Customer segments", ar: "شرائح العملاء" },
      { slug: "customers/accounts", label: "Customer accounts", ar: "حسابات العملاء" },
    ] },
  { id: "online-store", label: "Online store", ar: "المتجر الإلكتروني", icon: "store",
    blurb: "Themes, the visual editor, pages, menus, blog, languages and store preferences.", blurbAr: "الثيمات والمحرر المرئي والصفحات والقوائم والمدونة واللغات وتفضيلات المتجر.",
    articles: [
      { slug: "online-store/themes", label: "Choose and publish a theme", ar: "اختر سمة لمتجرك وانشرها", top: true },
      { slug: "online-store/visual-editor", label: "Customise your store with the visual editor", ar: "خصّص متجرك بالمحرر المرئي", top: true },
      { slug: "online-store/pages", label: "Pages", ar: "الصفحات", top: true },
      { slug: "online-store/menus", label: "Navigation menus", ar: "قوائم التنقل", top: true },
      { slug: "online-store/blog", label: "Blog", ar: "المدونة" },
      { slug: "online-store/preferences", label: "Store preferences and password", ar: "تفضيلات المتجر وكلمة المرور", top: true },
      { slug: "online-store/languages", label: "Languages and translations", ar: "اللغات والترجمة", top: true },
      { slug: "online-store/features", label: "Store features: wishlist, back in stock and more", ar: "ميزات المتجر: المفضلة والتنبيه بالتوفر وغيرها" },
      { slug: "online-store/apps", label: "Apps and the App Store", ar: "التطبيقات ومتجر التطبيقات" },
      { slug: "online-store/search", label: "Search and filters", ar: "البحث والمرشحات" },
      { slug: "online-store/custom-content", label: "Custom fields, custom content and custom pages", ar: "الحقول والمحتوى والصفحات المخصصة" },
    ] },
  { id: "domains", label: "Domains", ar: "النطاقات", icon: "globe",
    blurb: "Connect your own domain, with steps for each registrar.", blurbAr: "اربط نطاقك الخاص، مع خطوات لكل مسجّل نطاقات.",
    articles: [
      { slug: "domains/connect-a-domain", label: "Connect your domain", ar: "اربط نطاقك", top: true },
      { slug: "domains/godaddy", label: "GoDaddy", ar: "GoDaddy", top: true },
      { slug: "domains/namecheap", label: "Namecheap", ar: "Namecheap", top: true },
      { slug: "domains/cloudflare", label: "Cloudflare", ar: "Cloudflare", top: true },
      { slug: "domains/porkbun", label: "Porkbun", ar: "Porkbun" },
      { slug: "domains/qatar-domains", label: "Qatar .qa domains", ar: "نطاقات ‎.qa في قطر", top: true },
    ] },
  { id: "payments", label: "Payments", ar: "المدفوعات", icon: "credit-card",
    blurb: "Card gateways, pay-later providers, bank transfer and testing.", blurbAr: "بوابات البطاقات ومزودو الدفع الآجل والتحويل البنكي والاختبار.",
    articles: [
      { slug: "payments/payment-methods", label: "Choose your payment methods", ar: "اختر طرق الدفع", top: true },
      { slug: "payments/skipcash", label: "SkipCash", ar: "SkipCash", top: true },
      { slug: "payments/qnb", label: "QNB", ar: "QNB", top: true },
      { slug: "payments/sadad", label: "Sadad", ar: "سداد", top: true },
      { slug: "payments/myfatoorah", label: "MyFatoorah", ar: "ماي فاتورة", top: true },
      { slug: "payments/tap", label: "Tap Payments", ar: "Tap Payments", top: true },
      { slug: "payments/pay-later", label: "Pay later: Tabby, Tamara and PayLater", ar: "الدفع لاحقاً: تابي وتمارا وPayLater", top: true },
      { slug: "payments/checkout", label: "Checkout settings", ar: "إعدادات الدفع والطلب", top: true },
      { slug: "payments/bank-transfer", label: "Bank transfer and other manual methods", ar: "التحويل البنكي وطرق الدفع اليدوية" },
      { slug: "payments/test-payments", label: "Test payments before you launch", ar: "اختبر المدفوعات قبل الإطلاق" },
    ] },
  { id: "sales-channels", label: "Sales channels", ar: "قنوات البيع", icon: "store",
    blurb: "Your catalog on Facebook, Instagram and Google, Amazon orders, and cart links for social posts.", blurbAr: "كتالوجك في فيسبوك وإنستغرام وجوجل، وطلبات أمازون، وروابط السلة للمنشورات.",
    articles: [
      { slug: "sales-channels/social", label: "Facebook, Instagram, Google, TikTok and Snapchat", ar: "فيسبوك وإنستغرام وجوجل وتيك توك وسناب شات" },
      { slug: "sales-channels/cart-links", label: "Cart links for posts, influencers and chats", ar: "روابط السلة للمنشورات والمؤثرين والمحادثات" },
      { slug: "sales-channels/amazon", label: "Sell on Amazon", ar: "البيع في أمازون" },
      { slug: "sales-channels/point-of-sale", label: "Sell in your shop (point of sale)", ar: "البيع في متجرك (نقاط البيع)" },
    ] },
  { id: "shipping", label: "Shipping", ar: "الشحن", icon: "truck",
    blurb: "Shipping zones and rates, local delivery, pickup and couriers.", blurbAr: "مناطق الشحن وأسعاره والتوصيل المحلي والاستلام وشركات الشحن.",
    articles: [
      { slug: "shipping/zones-and-rates", label: "Shipping zones and rates", ar: "مناطق الشحن وأسعاره", top: true },
      { slug: "shipping/local-delivery", label: "Local delivery and pickup", ar: "التوصيل المحلي والاستلام من المتجر", top: true },
      { slug: "shipping/couriers", label: "Couriers: Aramex, DHL and Nbox", ar: "شركات الشحن: أرامكس وDHL وNbox", top: true },
    ] },
  { id: "taxes", label: "Taxes and invoices", ar: "الضرائب والفواتير", icon: "landmark",
    blurb: "VAT in each GCC country, tax invoices and credit notes.", blurbAr: "ضريبة القيمة المضافة في دول الخليج والفواتير الضريبية والإشعارات الدائنة.",
    articles: [
      { slug: "taxes/vat", label: "VAT in the GCC", ar: "ضريبة القيمة المضافة في الخليج", top: true },
      { slug: "taxes/invoices", label: "Tax invoices and credit notes", ar: "الفواتير الضريبية والإشعارات الدائنة" },
    ] },
  { id: "marketing", label: "Marketing", ar: "التسويق", icon: "megaphone",
    blurb: "Discounts, email campaigns, automations, reviews, product feeds and SEO.", blurbAr: "الخصومات وحملات البريد والأتمتة والتقييمات وخلاصات المنتجات وتحسين محركات البحث.",
    articles: [
      { slug: "marketing/discounts", label: "Discount codes and automatic discounts", ar: "أكواد الخصم والخصومات التلقائية", top: true },
      { slug: "marketing/email-campaigns", label: "Email campaigns", ar: "حملات البريد الإلكتروني" },
      { slug: "marketing/automations", label: "Automations", ar: "الأتمتة" },
      { slug: "marketing/post-purchase-offers", label: "Post-purchase offers", ar: "عروض ما بعد الشراء" },
      { slug: "marketing/launchpad", label: "Launchpad", ar: "منصة الإطلاق" },
      { slug: "marketing/workflows", label: "Workflows", ar: "سير العمل" },
      { slug: "marketing/loyalty", label: "Rewards and referrals", ar: "المكافآت ودعوات الأصدقاء" },
      { slug: "marketing/reviews", label: "Product reviews", ar: "تقييمات المنتجات" },
      { slug: "marketing/product-feeds", label: "Google and Meta product feeds", ar: "خلاصات المنتجات لجوجل وميتا" },
      { slug: "marketing/seo", label: "Get found on Google (SEO)", ar: "الظهور في جوجل (SEO)" },
      { slug: "marketing/tracking", label: "Google Analytics, Meta pixel and other tracking", ar: "Google Analytics وMeta Pixel وأدوات التتبع الأخرى" },
    ] },
  { id: "analytics", label: "Analytics", ar: "التحليلات", icon: "chart",
    blurb: "Your dashboard, reports and live view.", blurbAr: "لوحة المؤشرات والتقارير والعرض المباشر.",
    articles: [
      { slug: "analytics/dashboard", label: "Read your dashboard", ar: "اقرأ لوحة المؤشرات" },
      { slug: "analytics/reports", label: "Reports", ar: "التقارير" },
    ] },
  { id: "account", label: "Staff, billing and security", ar: "الفريق والفوترة والأمان", icon: "shield",
    blurb: "Staff and permissions, your plan, security, notifications, apps and partner accounts.", blurbAr: "الفريق والصلاحيات وخطتك والأمان والإشعارات والتطبيقات وحسابات الشركاء.",
    articles: [
      { slug: "account/team", label: "Staff and permissions", ar: "الفريق والصلاحيات", top: true },
      { slug: "account/plans-and-billing", label: "Plans and billing", ar: "الخطط والفوترة", top: true },
      { slug: "account/two-step-verification", label: "Two-step verification", ar: "التحقق بخطوتين", top: true },
      { slug: "account/passkeys", label: "Sign in with a passkey", ar: "سجّل الدخول بمفتاح مرور" },
      { slug: "account/notifications", label: "Emails to customers and staff", ar: "رسائل البريد للعملاء والفريق" },
      { slug: "account/apps", label: "Apps and API access", ar: "التطبيقات والوصول عبر الواجهة البرمجية" },
      { slug: "account/event-destinations", label: "Webhooks into your cloud", ar: "الويب هوك إلى سحابتك" },
      { slug: "account/partners", label: "Partner and agency accounts", ar: "حسابات الشركاء والوكالات" },
      { slug: "account/organizations", label: "Several stores as one organization", ar: "عدة متاجر كمؤسسة واحدة" },
      { slug: "account/ai-features", label: "AI: drafts, assistant and image tools", ar: "الذكاء الاصطناعي: المسودات والمساعد وأدوات الصور" },
    ] },
  { id: "troubleshooting", label: "Troubleshooting", ar: "حل المشكلات", icon: "life-buoy",
    blurb: "When a domain won't connect, emails don't arrive or payments fail.", blurbAr: "عندما لا يتصل النطاق، أو لا تصل الرسائل، أو تفشل المدفوعات.",
    articles: [
      { slug: "troubleshooting/domain-not-connecting", label: "My domain isn't connecting", ar: "نطاقي لا يتصل", top: true },
      { slug: "troubleshooting/emails-not-received", label: "Emails aren't arriving", ar: "الرسائل لا تصل", top: true },
      { slug: "troubleshooting/payments-failing", label: "Payments are failing", ar: "المدفوعات تفشل", top: true },
      { slug: "troubleshooting/cant-sign-in", label: "I can't sign in", ar: "لا أستطيع تسجيل الدخول", top: true },
      { slug: "troubleshooting/errors", label: "Errors in the admin", ar: "الأخطاء في لوحة التحكم" },
    ] },
  { id: "policies", label: "Policies and legal", ar: "السياسات والشؤون القانونية", icon: "scale",
    blurb: "Store policies, customer privacy requests and the glossary.", blurbAr: "سياسات المتجر وطلبات خصوصية العملاء ومسرد المصطلحات.",
    articles: [
      { slug: "policies/store-policies", label: "Store policies", ar: "سياسات المتجر", top: true },
      { slug: "policies/privacy-requests", label: "Customer privacy requests", ar: "طلبات خصوصية العملاء" },
      { slug: "glossary", label: "Glossary", ar: "مسرد المصطلحات" },
    ] },
];

export const helpArticles = helpSections.flatMap((s) => s.articles.map((a) => ({ ...a, section: s.id })));

/** Starlight sidebar groups for the help pages (astro.config.mjs). */
export function helpSidebar() {
  return [
    { slug: "help", label: "Help center", translations: { ar: "مركز المساعدة" } },
    ...helpSections.map((s) => ({
      label: s.label, translations: { ar: s.ar }, collapsed: s.id !== "getting-started",
      items: s.articles.map((a) => ({ slug: `help/${a.slug}`, label: a.label, translations: { ar: a.ar } })),
    })),
  ];
}
