import { useI18n } from "../lib/i18n";
import { useStore } from "../lib/store";
import { countries, countryName, useAddressSchema, type Address, type AddressField } from "../lib/customers";
import { Field, fieldError, Input, Select, Skeleton } from "./ui";

const value = (a: Address, key: string) => (key.startsWith("extra.") ? a.extra?.[key.slice(6)] ?? "" : (a[key as keyof Address] as string) ?? "");

function set(a: Address, key: string, v: string): Address {
  if (key.startsWith("extra.")) return { ...a, extra: { ...a.extra, [key.slice(6)]: v } };
  return { ...a, [key]: v };
}

// AddressForm renders the country's address schema (specs 10 §1): Qatar asks
// for zone/street/building, KSA for the national address, and so on.
export function AddressForm({ value: a, onChange, error, names = true, company = true, phone = true, errorPrefix = "" }: {
  value: Address; onChange: (a: Address) => void; error?: unknown; names?: boolean; company?: boolean; phone?: boolean;
  errorPrefix?: string; // "address." when the API nests the address
}) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const schema = useAddressSchema(id, a.country_code);
  const label = (f: AddressField) => f.label[locale] ?? f.label.en;
  const err = (key: string) => fieldError(error, errorPrefix + key);
  const listed = countries.includes(a.country_code) ? countries : [a.country_code, ...countries];

  return (
    <div className="space-y-3">
      <Field label={t("addr.country")} error={err("country_code")}>
        <Select value={a.country_code} onChange={(e) => onChange({ ...a, country_code: e.target.value, province_code: "", extra: {} })}>
          {listed.map((c) => <option key={c} value={c}>{countryName(c, locale)}</option>)}
        </Select>
      </Field>
      {names && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label={t("cust.first_name")} optional><Input value={a.first_name} onChange={(e) => onChange({ ...a, first_name: e.target.value })} /></Field>
          <Field label={t("cust.last_name")} optional><Input value={a.last_name} onChange={(e) => onChange({ ...a, last_name: e.target.value })} /></Field>
        </div>
      )}
      {company && <Field label={t("addr.company")} optional><Input value={a.company} onChange={(e) => onChange({ ...a, company: e.target.value })} /></Field>}
      {schema.isPending ? <Skeleton lines={3} /> : (
        <div className="grid gap-3 sm:grid-cols-2">
          {schema.data?.fields.map((f) => {
            const wide = f.key === "address1" || f.key === "address2";
            const v = value(a, f.key);
            return (
              <div key={f.key} className={wide ? "sm:col-span-2" : undefined}>
                <Field label={label(f)} optional={!f.required} hint={f.hint?.[locale] ?? f.hint?.en} error={err(f.key)}>
                  {f.options ? (
                    <Select value={v} onChange={(e) => onChange(set(a, f.key, e.target.value))}>
                      <option value="">—</option>
                      {f.options.map((o) => <option key={o.code} value={f.key === "city" ? o.label.en : o.code}>{o.label[locale] ?? o.label.en}</option>)}
                    </Select>
                  ) : (
                    <Input value={v} onChange={(e) => onChange(set(a, f.key, e.target.value))}
                      inputMode={f.pattern?.startsWith("[0-9]") ? "numeric" : undefined} dir={f.pattern ? "ltr" : undefined} />
                  )}
                </Field>
              </div>
            );
          })}
        </div>
      )}
      {phone && <Field label={t("addr.phone")} optional error={err("phone")}><Input type="tel" dir="ltr" value={a.phone} onChange={(e) => onChange({ ...a, phone: e.target.value })} /></Field>}
    </div>
  );
}
