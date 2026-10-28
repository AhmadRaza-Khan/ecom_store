import { useEffect, useRef, useState } from "preact/hooks";
import { Icon } from "./Icon";

type Labels = {
  formTitle: string; name: string; email: string; phone: string; phoneHint: string; company: string; companyHint: string;
  business: string; businessPlaceholder: string; topic: string; message: string; messagePlaceholder: string; send: string; sending: string;
  successTitle: string; successText: string; errorGeneric: string; errorRate: string; errorNetwork: string; required: string;
  invalidEmail: string; tooShort: string; privacy: string;
  topics: Record<string, string>; businesses: Record<string, string>;
};

type Props = { l: Labels; endpoint: string; turnstileKey: string; locale: "en" | "ar"; privacyHref: string; topic?: string };

type Turnstile = { render: (el: HTMLElement, o: Record<string, unknown>) => string; reset: (id: string) => void };
declare global { interface Window { turnstile?: Turnstile } }

const fields = ["name", "email", "phone", "company", "business_type", "topic", "message"] as const;
type Field = (typeof fields)[number];

/** The contact form: POST /public/v1/leads (internal/leads), emailed to sales. */
export default function ContactForm({ l, endpoint, turnstileKey, locale, privacyHref, topic = "sales" }: Props) {
  const started = useRef(Date.now());
  const widget = useRef<HTMLDivElement>(null);
  const widgetId = useRef<string | undefined>(undefined);
  const [token, setToken] = useState("");
  const [state, setState] = useState<"idle" | "sending" | "sent">("idle");
  const [error, setError] = useState("");
  const [errs, setErrs] = useState<Partial<Record<Field, string>>>({});
  const [sent, setSent] = useState({ name: "", email: "" });

  // A link can pick the topic (?topic=enterprise from the pricing page).
  useEffect(() => {
    const want = new URLSearchParams(location.search).get("topic");
    const select = document.getElementById("c-topic") as HTMLSelectElement | null;
    if (want && select && want in l.topics) select.value = want;
  }, []);

  useEffect(() => {
    if (!turnstileKey) return;
    const draw = () => {
      if (window.turnstile && widget.current && !widgetId.current)
        widgetId.current = window.turnstile.render(widget.current, { sitekey: turnstileKey, language: locale, callback: setToken, "expired-callback": () => setToken("") });
    };
    if (window.turnstile) return draw();
    const s = document.createElement("script");
    s.src = "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit";
    s.async = true;
    s.onload = draw;
    document.head.append(s);
  }, [turnstileKey, locale]);

  const submit = async (e: Event) => {
    e.preventDefault();
    const form = e.currentTarget as HTMLFormElement;
    const data = new FormData(form);
    const v = (k: string) => String(data.get(k) ?? "").trim();
    const local: Partial<Record<Field, string>> = {};
    if (!v("name")) local.name = l.required;
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v("email"))) local.email = l.invalidEmail;
    if (v("message").length < 10) local.message = l.tooShort;
    setErrs(local);
    setError("");
    if (Object.keys(local).length) {
      form.querySelector<HTMLElement>(`[name="${Object.keys(local)[0]}"]`)?.focus();
      return;
    }
    let utm: Record<string, string> = {};
    try {
      utm = Object.fromEntries((JSON.parse(sessionStorage.getItem("sq.attribution") || "[]") as [string, string][]).filter(([k]) => k.startsWith("utm_")));
    } catch { /* none */ }
    setState("sending");
    try {
      const res = await fetch(endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify({
          name: v("name"), email: v("email"), phone: v("phone"), company: v("company"), business_type: v("business_type"),
          topic: v("topic"), message: v("message"), lang: locale, page: location.pathname, utm,
          website: v("website"), elapsed_ms: Date.now() - started.current, turnstile: token,
        }),
      });
      if (res.ok) {
        setSent({ name: v("name"), email: v("email") });
        setState("sent");
        return;
      }
      const body = (await res.json().catch(() => ({}))) as { errors?: { field: string; message?: string }[]; detail?: string };
      if (res.status === 429) setError(l.errorRate);
      else if (body.errors?.length) {
        const fe: Partial<Record<Field, string>> = {};
        for (const x of body.errors) if ((fields as readonly string[]).includes(x.field)) fe[x.field as Field] = x.message || l.required;
        setErrs(fe);
        if (!Object.keys(fe).length) setError(body.detail || l.errorGeneric);
      } else setError(body.detail || l.errorGeneric);
      if (widgetId.current) window.turnstile?.reset(widgetId.current);
      setToken("");
    } catch {
      setError(navigator.onLine === false ? l.errorNetwork : l.errorGeneric);
    }
    setState("idle");
  };

  if (state === "sent") {
    return (
      <div class="form-card">
        <div class="form-success" role="status">
          <strong>{l.successTitle.replace("{name}", sent.name)}</strong>
          {l.successText.replace("{email}", sent.email)}
        </div>
      </div>
    );
  }

  const fieldProps = (k: Field) => ({ name: k, id: `c-${k}`, "aria-invalid": errs[k] ? true : undefined, "aria-describedby": errs[k] ? `c-${k}-err` : undefined });
  const err = (k: Field) => errs[k] && <span class="field-error" id={`c-${k}-err`}>{errs[k]}</span>;

  return (
    <form class="form-card" onSubmit={submit} noValidate>
      <h2 class="form-title">{l.formTitle}</h2>
      {error && <p class="form-error" role="alert">{error}</p>}
      <div class="form-grid">
        <div class="field"><label for="c-name">{l.name}</label><input {...fieldProps("name")} autoComplete="name" required maxLength={120} />{err("name")}</div>
        <div class="field"><label for="c-email">{l.email}</label><input {...fieldProps("email")} type="email" autoComplete="email" required maxLength={254} dir="ltr" />{err("email")}</div>
        <div class="field"><label for="c-phone">{l.phone} <span class="hint">· {l.phoneHint}</span></label><input {...fieldProps("phone")} type="tel" autoComplete="tel" defaultValue="+974 " maxLength={32} dir="ltr" />{err("phone")}</div>
        <div class="field"><label for="c-company">{l.company} <span class="hint">· {l.companyHint}</span></label><input {...fieldProps("company")} autoComplete="organization" maxLength={160} />{err("company")}</div>
        <div class="field"><label for="c-business_type">{l.business}</label>
          <select {...fieldProps("business_type")} defaultValue="">
            <option value="">{l.businessPlaceholder}</option>
            {Object.entries(l.businesses).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
          </select>{err("business_type")}
        </div>
        <div class="field"><label for="c-topic">{l.topic}</label>
          <select {...fieldProps("topic")} defaultValue={topic}>
            {Object.entries(l.topics).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
          </select>{err("topic")}
        </div>
        <div class="field wide"><label for="c-message">{l.message}</label><textarea {...fieldProps("message")} placeholder={l.messagePlaceholder} required maxLength={5000} />{err("message")}</div>
      </div>
      <div class="hp" aria-hidden="true"><label for="c-website">Website</label><input id="c-website" name="website" tabIndex={-1} autoComplete="off" /></div>
      {turnstileKey && <div class="turnstile" ref={widget} />}
      <button class="btn" type="submit" disabled={state === "sending"}>{state === "sending" ? l.sending : l.send}<Icon name="arrow-right" size={15} /></button>
      <p class="status-note"><a href={privacyHref}>{l.privacy}</a></p>
    </form>
  );
}
