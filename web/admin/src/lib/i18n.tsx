import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import en, { type Key } from "../locales/en";
import ar from "../locales/ar";

export type Locale = "en" | "ar";
const dicts: Record<Locale, Record<Key, string>> = { en, ar };

type Ctx = {
  locale: Locale;
  dir: "ltr" | "rtl";
  setLocale: (l: Locale) => void;
  t: (key: Key, vars?: Record<string, string | number>) => string;
  num: (n: number) => string;
  money: (n: number, currency: string) => string;
  date: (d: string | Date, opts?: Intl.DateTimeFormatOptions) => string;
  relative: (d: string | Date) => string;
  bytes: (n: number) => string;
};

const I18n = createContext<Ctx | null>(null);

function initial(): Locale {
  try {
    const saved = localStorage.getItem("ecom.locale");
    if (saved === "en" || saved === "ar") return saved;
  } catch {
    /* storage unavailable */
  }
  return navigator.language.toLowerCase().startsWith("ar") ? "ar" : "en";
}

export function I18nProvider({ children }: { children: ReactNode }) {
  const [locale, setLocaleState] = useState<Locale>(initial);
  const dir = locale === "ar" ? "rtl" : "ltr";

  useEffect(() => {
    document.documentElement.lang = locale;
    document.documentElement.dir = dir;
  }, [locale, dir]);

  const value = useMemo<Ctx>(() => {
    // Latin digits in Arabic UI: the common choice in the Gulf admin tools.
    const tag = locale === "ar" ? "ar-u-nu-latn" : "en";
    const nf = new Intl.NumberFormat(tag);
    const rtf = new Intl.RelativeTimeFormat(tag, { numeric: "auto" });
    return {
      locale,
      dir,
      setLocale: (l) => {
        try {
          localStorage.setItem("ecom.locale", l);
        } catch {
          /* storage unavailable */
        }
        // Set now, not in the effect: queries refetching for the new
        // language send it as Accept-Language (lib/api).
        document.documentElement.lang = l;
        setLocaleState(l);
      },
      t: (key, vars) => {
        let s = dicts[locale][key] ?? en[key] ?? key;
        if (vars) for (const [k, v] of Object.entries(vars)) s = s.replaceAll(`{${k}}`, String(v));
        return s;
      },
      num: (n) => nf.format(n),
      money: (n, currency) => new Intl.NumberFormat(tag, { style: "currency", currency }).format(n),
      date: (d, opts = { dateStyle: "medium" }) => new Intl.DateTimeFormat(tag, opts).format(new Date(d)),
      relative: (d) => {
        const secs = (new Date(d).getTime() - Date.now()) / 1000;
        const units: [Intl.RelativeTimeFormatUnit, number][] = [["day", 86400], ["hour", 3600], ["minute", 60]];
        for (const [u, s] of units) if (Math.abs(secs) >= s) return rtf.format(Math.round(secs / s), u);
        return rtf.format(Math.round(secs), "second");
      },
      bytes: (n) => {
        const units = ["B", "KB", "MB", "GB", "TB"];
        let i = 0;
        while (n >= 1024 && i < units.length - 1) (n /= 1024), i++;
        return `${nf.format(Math.round(n * 10) / 10)} ${units[i]}`;
      },
    };
  }, [locale, dir]);

  return <I18n.Provider value={value}>{children}</I18n.Provider>;
}

export function useI18n() {
  const c = useContext(I18n);
  if (!c) throw new Error("useI18n outside I18nProvider");
  return c;
}
