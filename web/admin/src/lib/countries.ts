// Mirrors internal/store/handles.go (SupportedCountries / DefaultsFor).
export const countries: { code: string; currency: string; locales: string[]; en: string; ar: string }[] = [
  { code: "QA", currency: "QAR", locales: ["ar", "en"], en: "Qatar", ar: "قطر" },
  { code: "AE", currency: "AED", locales: ["ar", "en"], en: "United Arab Emirates", ar: "الإمارات" },
  { code: "SA", currency: "SAR", locales: ["ar", "en"], en: "Saudi Arabia", ar: "السعودية" },
  { code: "KW", currency: "KWD", locales: ["ar", "en"], en: "Kuwait", ar: "الكويت" },
  { code: "BH", currency: "BHD", locales: ["ar", "en"], en: "Bahrain", ar: "البحرين" },
  { code: "OM", currency: "OMR", locales: ["ar", "en"], en: "Oman", ar: "عُمان" },
  { code: "JO", currency: "JOD", locales: ["ar", "en"], en: "Jordan", ar: "الأردن" },
  { code: "EG", currency: "EGP", locales: ["ar", "en"], en: "Egypt", ar: "مصر" },
  { code: "US", currency: "USD", locales: ["en"], en: "United States", ar: "الولايات المتحدة" },
  { code: "GB", currency: "GBP", locales: ["en"], en: "United Kingdom", ar: "المملكة المتحدة" },
];
export const currencies = ["QAR", "AED", "SAR", "KWD", "BHD", "OMR", "JOD", "EGP", "USD", "GBP", "EUR"];
