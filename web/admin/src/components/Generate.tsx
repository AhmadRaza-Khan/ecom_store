// "Generate" next to a field (specs-v2/54): the AI writes a draft from the
// record and the store's brand voice; the person reviews and edits it, then
// uses it. Nothing is saved until the page's own Save.
import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { RefreshCw, Sparkles } from "lucide-react";
import { aiApi, useAIStatus, type GenerateInput, type GenerateResult } from "../lib/ai";
import { ApiError } from "../lib/api";
import { useI18n } from "../lib/i18n";
import { useStore } from "../lib/store";
import { Banner, Button, Field, Input, Modal, Select, Textarea, cx } from "./ui";
import type { Key } from "../locales/en";

type Props = Omit<GenerateInput, "feature" | "tone" | "instructions"> & {
  feature: string;
  onUse: (fields: GenerateResult["fields"]) => void;
  label?: string;
  className?: string;
  size?: "sm" | "xs";
};

export function useCanGenerate(feature: string) {
  const { id } = useStore();
  const st = useAIStatus(id);
  return !!st?.enabled && st.features.includes(feature);
}

export function GenerateButton({ onUse, label, className, size = "xs", ...input }: Props) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  if (!useCanGenerate(input.feature)) return null;
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}
        className={cx("inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 font-medium text-brand hover:bg-brand-tint", size === "xs" ? "text-xs" : "text-sm", className)}>
        <Sparkles className="size-3.5" />{label ?? t("gen.generate")}
      </button>
      {open && <GenerateDialog input={input} onClose={() => setOpen(false)} onUse={(f) => { onUse(f); setOpen(false); }} />}
    </>
  );
}

function GenerateDialog({ input, onClose, onUse }: { input: Omit<GenerateInput, "tone" | "instructions">; onClose: () => void; onUse: (f: GenerateResult["fields"]) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const st = useAIStatus(id);
  const [tone, setTone] = useState("");
  const [instructions, setInstructions] = useState("");
  const [result, setResult] = useState<GenerateResult | null>(null);
  const [fields, setFields] = useState<GenerateResult["fields"]>({});
  const gen = useMutation({
    mutationFn: () => aiApi(id!).generate({ ...input, tone, instructions }),
    onSuccess: (r) => { setResult(r); setFields(r.fields); },
  });
  const err = gen.error;
  const credits = st?.credits;
  return (
    <Modal open size="md" title={<span className="flex items-center gap-2"><Sparkles className="size-4 text-brand" />{t(`gen.feature.${input.feature}` as Key)}</span>} onClose={onClose}
      footer={<>
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        {result
          ? <><Button loading={gen.isPending} onClick={() => gen.mutate()}><RefreshCw className="size-4" />{t("gen.again")}</Button>
            <Button variant="primary" onClick={() => onUse(fields)}>{t("gen.use")}</Button></>
          : <Button variant="primary" loading={gen.isPending} onClick={() => gen.mutate()}><Sparkles className="size-4" />{t("gen.generate")}</Button>}
      </>}>
      <div className="grid gap-3 sm:grid-cols-[180px_1fr]">
        <Field label={t("gen.tone")}>
          <Select value={tone} onChange={(e) => setTone(e.target.value)}>
            <option value="">{t("gen.tone.brand")}</option>
            {st?.tones.map((x) => <option key={x} value={x}>{t(`gen.tone.${x}` as Key)}</option>)}
          </Select>
        </Field>
        <Field label={t("gen.instructions")} optional>
          <Input value={instructions} maxLength={1000} placeholder={t(`gen.hint.${input.feature}` as Key)} onChange={(e) => setInstructions(e.target.value)} />
        </Field>
      </div>
      {err && <Banner tone="critical">{err instanceof ApiError ? err.message : t("gen.failed")}</Banner>}
      {result && (
        <div className="space-y-3">
          {result.note === "review_legally" && <Banner tone="warning">{t("gen.review_legally")}</Banner>}
          {result.warnings.map((w) => {
            const [kind, what] = w.split(":");
            return <Banner key={w} tone="warning">{kind === "banned" ? t("gen.warn.banned", { word: what }) : t("gen.warn.long", { field: t(`gen.field.${what}` as Key) })}</Banner>;
          })}
          {Object.entries(fields).map(([k, v]) => (
            <Field key={k} label={t(`gen.field.${k}` as Key)}>
              {Array.isArray(v)
                ? <Textarea rows={Math.min(10, v.length + 1)} value={v.join("\n")} onChange={(e) => setFields({ ...fields, [k]: e.target.value.split("\n") })} />
                : k.endsWith("html")
                  ? <div className="space-y-2">
                    <iframe title={t(`gen.field.${k}` as Key)} sandbox="" srcDoc={previewDoc(v)} className="h-64 w-full rounded-lg border border-line bg-subtle" />
                    <details className="text-xs text-ink-muted"><summary className="cursor-pointer">{t("gen.edit_html")}</summary>
                      <Textarea rows={6} dir="ltr" className="mt-1 font-mono text-xs" value={v} onChange={(e) => setFields({ ...fields, [k]: e.target.value })} /></details>
                  </div>
                  : <Textarea rows={k === "body" ? 6 : 2} dir="auto" value={v} onChange={(e) => setFields({ ...fields, [k]: e.target.value })} />}
            </Field>
          ))}
          <p className="text-xs text-ink-muted">{t("gen.draft_note")}{credits && <> · {t("gen.credits", { n: result.credits.toFixed(1) })}</>}</p>
        </div>
      )}
    </Modal>
  );
}

// previewDoc shows a draft's HTML in a sandboxed frame (no scripts, no
// access to the admin), in the page's direction.
function previewDoc(html: string) {
  const dir = document.documentElement.dir || "ltr";
  return `<!doctype html><html dir="${dir}"><head><meta charset="utf-8"><style>body{font:14px/1.6 system-ui,sans-serif;margin:12px;color:#1c1917}h3{font-size:15px;margin:12px 0 4px}p{margin:0 0 8px}ul,ol{margin:0 0 8px;padding-inline-start:20px}</style></head><body dir="auto">${html}</body></html>`;
}
