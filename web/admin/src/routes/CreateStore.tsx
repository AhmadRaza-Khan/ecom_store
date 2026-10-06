import { useEffect, useState } from "react";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useMutation, useQuery } from "@tanstack/react-query";
import { api, storePath } from "../lib/api";
import { useI18n } from "../lib/i18n";
import { countries, currencies } from "../lib/countries";
import { useStoreEvents } from "../lib/realtime";
import { TopBar } from "../components/Shell";
import { Banner, Button, Card, cx, Field, fieldError, Input, Select, Spinner } from "../components/ui";

type HandleCheck = { handle: string; available: boolean; reason?: string; url: string };
type Created = { store_id: string; handle: string };
type Provisioning = { finished: boolean; steps: { name: string; state: "pending" | "done" | "failed" }[] };

const colors = ["#1c1917", "#9f1239", "#0f766e", "#1d4ed8", "#a16207", "#6d28d9"];

function useDebounced<T>(v: T, ms = 300) {
  const [d, setD] = useState(v);
  useEffect(() => {
    const id = setTimeout(() => setD(v), ms);
    return () => clearTimeout(id);
  }, [v, ms]);
  return d;
}

export function CreateStore() {
  const { t, locale } = useI18n();
  const { org } = useSearch({ strict: false }) as { org?: string };
  const [step, setStep] = useState(1);
  const [name, setName] = useState("");
  const [handle, setHandle] = useState("");
  const [handleEdited, setHandleEdited] = useState(false);
  const [country, setCountry] = useState("QA");
  const [currency, setCurrency] = useState("QAR");
  const [locales, setLocales] = useState<string[]>(["ar", "en"]);
  const [color, setColor] = useState(colors[0]);
  const [created, setCreated] = useState<Created | null>(null);

  const dName = useDebounced(name);
  const dHandle = useDebounced(handle);
  const check = useQuery({
    queryKey: ["handle-check", handleEdited ? dHandle : "", handleEdited ? "" : dName],
    enabled: handleEdited ? dHandle.length > 0 : dName.trim().length > 0,
    queryFn: () => api<HandleCheck>(`/admin/v1/stores/handles/check?${new URLSearchParams(handleEdited ? { handle: dHandle } : { name: dName })}`),
  });
  useEffect(() => {
    if (!handleEdited && check.data) setHandle(check.data.handle);
  }, [check.data, handleEdited]);

  const pickCountry = (code: string) => {
    setCountry(code);
    const c = countries.find((x) => x.code === code);
    if (c) { setCurrency(c.currency); setLocales(c.locales); }
  };

  const create = useMutation({
    mutationFn: () => api<Created>(org ? `/admin/v1/partners/${org}/development-stores` : "/admin/v1/stores", {
      body: { name, handle, country, currency, locales, color },
    }),
    onSuccess: setCreated,
  });

  if (created) return <ProvisioningScreen created={created} name={name} />;

  const total = 3;
  const err = create.error;
  const canNext = step === 1 ? name.trim() !== "" && !!check.data?.available : true;
  return (
    <div className="min-h-full">
      <TopBar />
      <form className="mx-auto max-w-xl space-y-4 px-4 py-8" onSubmit={(e) => {
        e.preventDefault();
        if (step < total) setStep(step + 1); else create.mutate();
      }}>
        <div>
          <p className="text-sm text-stone-500">{t("create.step", { n: step, total })}</p>
          <h1 className="text-xl font-semibold">{t("create.title")}</h1>
        </div>
        {err && <Banner tone="critical">{err.message}</Banner>}
        <Card>
          <div className="space-y-4">
            {step === 1 && (
              <>
                <Field label={t("create.name")} hint={t("create.name_hint")} error={fieldError(err, "name")}>
                  <Input autoFocus value={name} maxLength={100} onChange={(e) => setName(e.target.value)} />
                </Field>
                <Field label={t("create.address")} error={fieldError(err, "handle")}>
                  <div className="flex items-center gap-1" dir="ltr">
                    <Input value={handle} onChange={(e) => { setHandleEdited(true); setHandle(e.target.value.toLowerCase()); }} className="flex-1" />
                    <span className="text-sm text-stone-500">.{import.meta.env.VITE_STOREFRONT_DOMAIN}</span>
                  </div>
                </Field>
                {check.isFetching ? <Spinner className="size-4" /> : check.data && (
                  <p className={cx("text-sm", check.data.available ? "text-emerald-700" : "text-red-700")}>
                    {check.data.available ? `✓ ${t("create.available")}` : t(`create.reason.${check.data.reason ?? "taken"}` as "create.reason.taken")}
                  </p>
                )}
              </>
            )}
            {step === 2 && (
              <>
                <Field label={t("create.country")}>
                  <Select value={country} onChange={(e) => pickCountry(e.target.value)}>
                    {countries.map((c) => <option key={c.code} value={c.code}>{c[locale]}</option>)}
                  </Select>
                </Field>
                <Field label={t("create.currency")} hint={t("create.currency_hint")}>
                  <Select value={currency} onChange={(e) => setCurrency(e.target.value)}>{currencies.map((c) => <option key={c}>{c}</option>)}</Select>
                </Field>
                <fieldset className="space-y-2">
                  <legend className="text-sm font-medium">{t("create.languages")}</legend>
                  {[["ar", "العربية"], ["en", "English"]].map(([code, label]) => (
                    <label key={code} className="flex items-center gap-2 text-sm">
                      <input type="checkbox" checked={locales.includes(code)}
                        onChange={(e) => setLocales(e.target.checked ? [...locales, code] : locales.length > 1 ? locales.filter((l) => l !== code) : locales)} />
                      {label}
                    </label>
                  ))}
                </fieldset>
              </>
            )}
            {step === 3 && (
              <Field label={t("create.look")} hint={t("create.look_hint")}>
                <div className="flex flex-wrap gap-3 pt-1">
                  {colors.map((c) => (
                    <button type="button" key={c} aria-label={c} aria-pressed={color === c} onClick={() => setColor(c)}
                      className={cx("size-10 rounded-full ring-offset-2", color === c && "ring-2 ring-stone-900")} style={{ background: c }} />
                  ))}
                </div>
              </Field>
            )}
          </div>
        </Card>
        <div className="flex justify-between">
          {step > 1 ? <Button type="button" onClick={() => setStep(step - 1)}>{t("common.back")}</Button> : <Link to="/stores"><Button type="button">{t("common.cancel")}</Button></Link>}
          <Button variant="primary" type="submit" disabled={!canNext} loading={create.isPending}>{step < total ? t("common.continue") : t("create.submit")}</Button>
        </div>
      </form>
    </div>
  );
}

function ProvisioningScreen({ created, name }: { created: Created; name: string }) {
  const { t } = useI18n();
  const navigate = useNavigate();
  const status = useQuery({
    queryKey: ["provisioning", created.store_id],
    queryFn: () => api<Provisioning>(storePath(created.store_id, "/provisioning")),
    refetchInterval: (q) => (q.state.data?.finished ? false : 3000), // fallback if the stream is unavailable
  });
  useStoreEvents(created.store_id, (e) => { if (e.type.startsWith("provisioning.")) status.refetch(); });
  const done = status.data?.finished;
  useEffect(() => {
    if (done) {
      const id = setTimeout(() => navigate({ to: "/store/$handle", params: { handle: created.handle } }), 1200);
      return () => clearTimeout(id);
    }
  }, [done, navigate, created.handle]);

  const label = (n: string) => (["domain", "subscription", "activate"].includes(n) ? t(`create.step.${n}` as "create.step.domain") : t("create.step.other"));
  return (
    <div className="min-h-full">
      <TopBar />
      <div className="mx-auto max-w-md space-y-4 px-4 py-16 text-center">
        <h1 className="text-xl font-semibold">{done ? t("create.ready") : t("create.provisioning", { name })}</h1>
        {!done && <p className="text-sm text-stone-600">{t("create.provisioning_hint")}</p>}
        <Card>
          <ol className="space-y-2 text-start text-sm">
            {status.data?.steps.map((s) => (
              <li key={s.name} className="flex items-center gap-2">
                {s.state === "done" ? <span className="text-emerald-600">✓</span> : s.state === "failed" ? <Spinner className="size-3.5 text-amber-600" /> : <Spinner className="size-3.5 text-stone-400" />}
                <span className={cx(s.state === "done" && "text-stone-500")}>{label(s.name)}</span>
                {s.state === "failed" && <span className="text-xs text-amber-700">{t("create.failed_step")}</span>}
              </li>
            )) ?? <Spinner />}
          </ol>
        </Card>
        {done && <Link to="/store/$handle" params={{ handle: created.handle }}><Button variant="primary">{t("create.open")}</Button></Link>}
      </div>
    </div>
  );
}
