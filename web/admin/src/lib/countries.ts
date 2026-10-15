// Mirrors internal/store/handles.go (SupportedCountries / DefaultsFor).
export const countries: { code: string; currency: string; locales: string[]; en: string; ar: string }[] = [
  { code: "QA", currency: "QAR", locales: ["en", "ar"], en: "Qatar", ar: "قطر" },
  { code: "AE", currency: "AED", locales: ["en", "ar"], en: "United Arab Emirates", ar: "الإمارات" },
  { code: "SA", currency: "SAR", locales: ["en", "ar"], en: "Saudi Arabia", ar: "السعودية" },
  { code: "KW", currency: "KWD", locales: ["en", "ar"], en: "Kuwait", ar: "الكويت" },
  { code: "BH", currency: "BHD", locales: ["en", "ar"], en: "Bahrain", ar: "البحرين" },
  { code: "OM", currency: "OMR", locales: ["en", "ar"], en: "Oman", ar: "عُمان" },
  { code: "JO", currency: "JOD", locales: ["en", "ar"], en: "Jordan", ar: "الأردن" },
  { code: "EG", currency: "EGP", locales: ["en", "ar"], en: "Egypt", ar: "مصر" },
  { code: "US", currency: "USD", locales: ["en"], en: "United States", ar: "الولايات المتحدة" },
  { code: "GB", currency: "GBP", locales: ["en"], en: "United Kingdom", ar: "المملكة المتحدة" },
];
export const currencies = ["QAR", "AED", "SAR", "KWD", "BHD", "OMR", "JOD", "EGP", "USD", "GBP", "EUR"];
