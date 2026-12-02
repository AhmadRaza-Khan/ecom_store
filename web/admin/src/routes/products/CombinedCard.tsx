// The product's Combined listing card (specs-v2/64): separate products
// (one per colour, say) shown to shoppers as one product with an option.
// This product leads the family (its page sends shoppers to a child), is a
// child (shown with a link to the family), or is on its own. Saved on its
// own (PUT /products/{id}/combined-listing), apart from the product form.
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowDown, ArrowUp, Layers, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, confirmDialog, Field, fieldError, Input, Select, Skeleton, useToast } from "../../components/ui";
import { ResourcePicker } from "../discounts/Pickers";
import type { Ref } from "../../lib/discounts";

type Child = { product_id: string; title: string; handle: string; status: string; option_value: string; swatch_color: string | null; swatch_asset_id: string | null; position: number };
type Listing = { role: "parent" | "child" | ""; parent_product_id: string; parent_title: string; option_name: string; children: Child[]; version: number };
type Row = { product_id: string; title: string; status: string; option_value: string; swatch_color: string };

const hex = /^#[0-9a-fA-F]{6}$/;
const rowError = (err: unknown, i: number) =>
  fieldError(err, `children.${i}.product_id`) ?? fieldError(err, `children.${i}.option_value`) ?? fieldError(err, `children.${i}.swatch_color`);

export function CombinedCard({ productId, handle }: { productId: string; handle: string }) {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "product", productId, "combined"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Listing>(storePath(id!, `/products/${productId}/combined-listing`)) });
  const [open, setOpen] = useState(false);
  const [option, setOption] = useState("Color");
  const [rows, setRows] = useState<Row[]>([]);
  const [pick, setPick] = useState<Ref[]>([]);
  useEffect(() => {
    const l = q.data;
    if (!l) return;
    setOpen(l.role === "parent");
    if (l.role === "parent") {
      setOption(l.option_name);
      setRows(l.children.map((c) => ({ product_id: c.product_id, title: c.title, status: c.status, option_value: c.option_value, swatch_color: c.swatch_color ?? "" })));
    }
  }, [q.data]);
  const done = (l: Listing | null) => {
    if (l) qc.setQueryData(key, l); else void qc.invalidateQueries({ queryKey: key });
    void qc.invalidateQueries({ queryKey: ["store", id, "product", productId], exact: true });
    toast(t("common.saved"));
  };
  const save = useMutation({
    mutationFn: () => api<Listing>(storePath(id!, `/products/${productId}/combined-listing`), { method: "PUT", body: {
      option_name: option.trim(),
      children: rows.map((r) => ({ product_id: r.product_id, option_value: r.option_value.trim(), swatch_color: hex.test(r.swatch_color) ? r.swatch_color : null })),
      version: q.data?.version ?? 0,
    } }),
    onSuccess: done,
  });
  const remove = useMutation({
    mutationFn: () => api<void>(storePath(id!, `/products/${productId}/combined-listing`), { method: "DELETE" }),
    onSuccess: () => { setRows([]); done(null); },
  });
  const edit = can("products.edit");
  const l = q.data;
  const err = save.error ?? remove.error;
  if (!l) return <Card title={t("combined.title")}><Skeleton lines={2} /></Card>;

  if (l.role === "child") {
    return (
      <Card title={t("combined.title")}>
        <p className="flex items-start gap-2 text-sm">
          <Layers className="mt-0.5 size-4 shrink-0 text-ink-muted" />
          <span>
            {t("combined.child_of", { option: l.option_name, value: l.children.find((c) => c.product_id === productId)?.option_value ?? "" })}{" "}
            <Link to="/store/$handle/products/$productId" params={{ handle, productId: l.parent_product_id }} className="font-medium underline">{l.parent_title}</Link>
          </span>
        </p>
      </Card>
    );
  }

  const move = (i: number, d: number) => {
    const j = i + d;
    if (j < 0 || j >= rows.length) return;
    const next = [...rows];
    [next[i], next[j]] = [next[j], next[i]];
    setRows(next);
  };
  const add = (v: Ref[]) => {
    const r = v.at(-1);
    setPick([]);
    if (!r || r.id === productId || rows.some((x) => x.product_id === r.id)) return;
    setRows([...rows, { product_id: r.id, title: r.title, status: "active", option_value: "", swatch_color: "" }]);
  };

  return (
    <Card title={t("combined.title")}>
      {!open ? (
        <div className="space-y-3">
          <p className="text-sm text-ink-muted">{t("combined.intro")}</p>
          {edit && <Button size="sm" onClick={() => setOpen(true)}><Layers className="size-3.5" />{t("combined.start")}</Button>}
        </div>
      ) : (
        <div className="space-y-4">
          <p className="text-sm text-ink-muted">{t("combined.parent_hint")}</p>
          {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
          {fieldError(err, "parent") && <Banner tone="critical">{fieldError(err, "parent")}</Banner>}
          <Field label={t("combined.option_name")} hint={t("combined.option_name_hint")} error={fieldError(err, "option_name")}>
            <Input className="max-w-xs" disabled={!edit} value={option} maxLength={60} onChange={(e) => setOption(e.target.value)} />
          </Field>
          <Field label={t("combined.children")} error={fieldError(err, "children")}>
            <ul className="space-y-2">
              {rows.map((r, i) => (
                <li key={r.product_id} className="flex flex-wrap items-center gap-2 rounded-lg border border-line p-2">
                  <span className="min-w-0 flex-1 truncate text-sm font-medium">
                    {r.title}{r.status !== "active" && <> <Badge>{t("combined.not_shown")}</Badge></>}
                  </span>
                  <Input className="w-32" aria-label={t("combined.value")} placeholder={t("combined.value")} disabled={!edit} value={r.option_value} maxLength={100}
                    onChange={(e) => setRows(rows.map((x, j) => (j === i ? { ...x, option_value: e.target.value } : x)))} />
                  <input type="color" aria-label={t("combined.swatch")} disabled={!edit} className="h-9 w-10 cursor-pointer rounded border border-line bg-white"
                    value={hex.test(r.swatch_color) ? r.swatch_color : "#cccccc"}
                    onChange={(e) => setRows(rows.map((x, j) => (j === i ? { ...x, swatch_color: e.target.value } : x)))} />
                  {r.swatch_color && edit && <Button variant="plain" size="sm" onClick={() => setRows(rows.map((x, j) => (j === i ? { ...x, swatch_color: "" } : x)))}>{t("combined.no_swatch")}</Button>}
                  {edit && <>
                    <Button variant="plain" aria-label={t("combined.up")} disabled={i === 0} onClick={() => move(i, -1)}><ArrowUp className="size-4" /></Button>
                    <Button variant="plain" aria-label={t("combined.down")} disabled={i === rows.length - 1} onClick={() => move(i, 1)}><ArrowDown className="size-4" /></Button>
                    <Button variant="plain" aria-label={t("common.remove")} onClick={() => setRows(rows.filter((_, j) => j !== i))}><Trash2 className="size-4" /></Button>
                  </>}
                  {rowError(err, i) && <p className="w-full text-xs text-critical">{rowError(err, i)}</p>}
                </li>
              ))}
            </ul>
          </Field>
          {edit && rows.length < 50 && (
            <Field label={t("combined.add")} hint={t("combined.add_hint")}>
              <ResourcePicker kind="product" value={pick} onChange={add} />
            </Field>
          )}
          {edit && (
            <div className="flex flex-wrap justify-end gap-2">
              {l.role === "parent" ? (
                <Button variant="critical" loading={remove.isPending} onClick={async () => {
                  if (await confirmDialog({ title: t("combined.break_title"), body: t("combined.break_body"), confirmLabel: t("combined.break"), tone: "critical" })) remove.mutate();
                }}>{t("combined.break")}</Button>
              ) : (
                <Button onClick={() => { setOpen(false); setRows([]); }}>{t("common.cancel")}</Button>
              )}
              <Button variant="primary" loading={save.isPending} disabled={rows.length === 0 || !option.trim()} onClick={() => save.mutate()}>{t("combined.save")}</Button>
            </div>
          )}
        </div>
      )}
    </Card>
  );
}

// FamilyDisplayCard: a collection's (or the store search's) choice between
// each product on its own and one card per family. Saves as soon as it's
// changed.
export function FamilyDisplayCard({ path, field, permission, hint }: {
  path: string; field: "combined_display" | "search_display"; permission: string; hint: string;
}) {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "combined-display", path];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Record<string, string>>(storePath(id!, path)) });
  const save = useMutation({
    mutationFn: (v: string) => api<Record<string, string>>(storePath(id!, path), { method: "PUT", body: { [field]: v } }),
    onSuccess: (d) => { qc.setQueryData(key, d); toast(t("common.saved")); },
  });
  const value = save.isPending ? save.variables : q.data?.[field];
  return (
    <Card title={t("combined.display")}>
      {!q.data ? <Skeleton lines={2} /> : (
        <div className="space-y-2">
          <Select aria-label={t("combined.display")} value={value} disabled={!can(permission) || save.isPending} onChange={(e) => save.mutate(e.target.value)}>
            <option value="children">{t("combined.display.children")}</option>
            <option value="family">{t("combined.display.family")}</option>
          </Select>
          <p className="text-xs text-ink-muted">{hint}</p>
          {save.error && <p className="text-xs text-critical">{save.error.message}</p>}
        </div>
      )}
    </Card>
  );
}
