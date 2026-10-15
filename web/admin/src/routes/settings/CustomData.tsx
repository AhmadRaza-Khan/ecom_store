import { useState } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { metafieldTypes, type Definition } from "../../lib/catalog";
import { Badge, Banner, Button, Card, confirmDialog, cx, Field, fieldError, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { draftOf, MetafieldsCard, toValue, type MetaDrafts } from "../products/MetafieldsCard";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

const owners = ["product", "variant", "collection"] as const;

export function typeLabel(t: (k: Key, v?: Record<string, string | number>) => string, type: string) {
  const base = type.replace(/^list\./, "");
  const name = t(`type.${base}` as Key);
  return type.startsWith("list.") ? t("type.list", { type: name }) : name;
}

type MODef = { id: string; type: string; name: string; description: string; fields: FieldDef[]; display_name_field: string; storefront_access: boolean; entries_count: number; version: number };
type FieldDef = { key: string; name: string; type: string; required: boolean; validations: Definition["validations"] };

export function CustomDataSettings() {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [owner, setOwner] = useState<(typeof owners)[number]>("product");
  const [adding, setAdding] = useState(false);
  const [moEditing, setMoEditing] = useState<MODef | "new" | null>(null);
  const manage = can("settings.general");
  const defs = useQuery({ queryKey: ["store", id, "metafield-definitions", owner], enabled: !!id,
    queryFn: () => api<{ data: Definition[] }>(storePath(id!, `/metafield-definitions?owner_type=${owner}`)) });
  const mos = useQuery({ queryKey: ["store", id, "metaobject-definitions"], enabled: !!id && can("online_store.content"),
    queryFn: () => api<{ data: MODef[] }>(storePath(id!, "/metaobject-definitions")) });
  const del = useMutation({
    mutationFn: (d: Definition) => api(storePath(id!, `/metafield-definitions/${d.id}`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "metafield-definitions"] }),
    onError: (e) => toast(e.message, true),
  });

  return (
    <Page title={t("custom.title")} back={<BackToSettings />} narrow>
      <p className="text-sm text-stone-600">{t("custom.hint")}</p>
      <Card title={t("product.metafields")} actions={manage && <Button onClick={() => setAdding(true)}>{t("custom.add_definition")}</Button>}>
        <div className="mb-3 flex gap-1">
          {owners.map((o) => (
            <button key={o} onClick={() => setOwner(o)} className={cx("rounded-full px-3 py-1 text-sm", owner === o ? "bg-brand text-white" : "bg-stone-100 hover:bg-stone-200")}>{t(`custom.owner.${o}`)}</button>
          ))}
        </div>
        {defs.isPending ? <Skeleton /> : defs.data?.data.length === 0 ? <p className="text-sm text-stone-500">{t("common.none")}</p> : (
          <ul className="-mx-4 divide-y divide-stone-100">
            {defs.data?.data.map((d) => (
              <li key={d.id} className="flex items-center gap-3 px-4 py-2.5 text-sm">
                <div className="min-w-0 flex-1">
                  <div className="font-medium">{d.name}</div>
                  <div className="text-xs text-stone-500" dir="ltr">{d.namespace}.{d.key}</div>
                </div>
                <Badge>{typeLabel(t, d.type)}</Badge>
                {d.storefront_access && <Badge tone="info">Liquid</Badge>}
                {manage && <Button variant="plain" aria-label={t("custom.delete_definition")} onClick={async () => { if (await confirmDialog({ title: t("custom.delete_definition_confirm", { name: d.name }), confirmLabel: t("common.delete"), tone: "critical" })) del.mutate(d); }}>✕</Button>}
              </li>
            ))}
          </ul>
        )}
      </Card>
      {can("online_store.content") && (
        <Card title={t("custom.metaobjects")} actions={manage && <Button onClick={() => setMoEditing("new")}>{t("custom.add_metaobject_type")}</Button>}>
          {mos.data?.data.length === 0 ? <p className="text-sm text-stone-500">{t("common.none")}</p> : (
            <ul className="-mx-4 divide-y divide-stone-100">
              {mos.data?.data.map((d) => (
                <li key={d.id} className="flex items-center gap-3 px-4 py-2.5 text-sm">
                  <div className="min-w-0 flex-1">
                    <div className="font-medium">{d.name}</div>
                    <div className="text-xs text-stone-500" dir="ltr">{d.type} · {t("custom.entries", { n: d.entries_count })}</div>
                  </div>
                  <Link to="/store/$handle/storefront/custom-content/$type" params={{ handle, type: d.type }}><Button>{t("custom.open_entries")}</Button></Link>
                  {manage && <Button variant="plain" onClick={() => setMoEditing(d)}>✎</Button>}
                </li>
              ))}
            </ul>
          )}
        </Card>
      )}
      {adding && <DefinitionModal owner={owner} onClose={() => setAdding(false)} />}
      {moEditing && <MetaobjectTypeModal def={moEditing === "new" ? null : moEditing} onClose={() => setMoEditing(null)} />}
    </Page>
  );
}

function DefinitionModal({ owner, onClose }: { owner: string; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const [name, setName] = useState("");
  const [nsKey, setNsKey] = useState("custom.");
  const [type, setType] = useState<string>("single_line_text");
  const [description, setDescription] = useState("");
  const [choices, setChoices] = useState("");
  const [storefront, setStorefront] = useState(true);
  const autoKey = (n: string) => "custom." + n.toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "_").replace(/^_|_$/g, "").slice(0, 64);
  const create = useMutation({
    mutationFn: () => {
      const [namespace, ...rest] = nsKey.split(".");
      return api(storePath(id!, "/metafield-definitions"), {
        body: { owner_type: owner, namespace, key: rest.join("."), name, description, type, storefront_access: storefront,
          validations: choices.trim() ? { choices: choices.split("\n").map((c) => c.trim()).filter(Boolean) } : {} },
      });
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "metafield-definitions"] }); onClose(); },
  });
  const err = create.error;
  return (
    <Modal open variant="sheet" title={t("custom.add_definition")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={create.isPending} disabled={!name} onClick={() => create.mutate()}>{t("common.save")}</Button></>}>
      {err && <Banner tone="critical">{err.message}</Banner>}
      <Field label={t("custom.name")} error={fieldError(err, "name")}><Input autoFocus value={name} onChange={(e) => { setName(e.target.value); if (nsKey === "custom." || nsKey === autoKey(name)) setNsKey(autoKey(e.target.value)); }} /></Field>
      <Field label={t("custom.namespace_key")} error={fieldError(err, "key") ?? fieldError(err, "namespace")}><Input dir="ltr" value={nsKey} onChange={(e) => setNsKey(e.target.value)} /></Field>
      <Field label={t("custom.type")}>
        <Select value={type} onChange={(e) => setType(e.target.value)}>{metafieldTypes.map((x) => <option key={x} value={x}>{typeLabel(t, x)}</option>)}</Select>
      </Field>
      {type === "single_line_text" && <Field label={t("custom.choices")} optional><Textarea rows={3} value={choices} onChange={(e) => setChoices(e.target.value)} /></Field>}
      <Field label={t("custom.description")} optional><Input value={description} onChange={(e) => setDescription(e.target.value)} /></Field>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={storefront} onChange={(e) => setStorefront(e.target.checked)} />{t("custom.storefront")}</label>
    </Modal>
  );
}

function MetaobjectTypeModal({ def, onClose }: { def: MODef | null; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const [name, setName] = useState(def?.name ?? "");
  const [type, setType] = useState(def?.type ?? "");
  const [fields, setFields] = useState<FieldDef[]>(def?.fields ?? [{ key: "name", name: "Name", type: "single_line_text", required: true, validations: {} }]);
  const [display, setDisplay] = useState(def?.display_name_field ?? "name");
  const save = useMutation({
    mutationFn: () => {
      const body = { type, name, fields, display_name_field: display, storefront_access: true, version: def?.version ?? 0 };
      return def ? api(storePath(id!, `/metaobject-definitions/${def.id}`), { method: "PUT", body }) : api(storePath(id!, "/metaobject-definitions"), { body });
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "metaobject-definitions"] }); onClose(); },
  });
  const setField = (i: number, patch: Partial<FieldDef>) => setFields(fields.map((f, j) => (j === i ? { ...f, ...patch } : f)));
  return (
    <Modal open variant="sheet" title={def ? def.name : t("custom.add_metaobject_type")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {save.error && <Banner tone="critical">{save.error.message}</Banner>}
      <Field label={t("custom.name")}><Input autoFocus value={name} onChange={(e) => { setName(e.target.value); if (!def) setType(e.target.value.toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_|_$/g, "")); }} /></Field>
      <Field label={t("custom.type")}><Input dir="ltr" value={type} disabled={!!def} onChange={(e) => setType(e.target.value)} /></Field>
      <div className="space-y-2">
        <span className="text-sm font-medium">{t("custom.fields")}</span>
        {fields.map((f, i) => (
          <div key={i} className="grid gap-2 rounded-lg border border-stone-200 p-2 sm:grid-cols-[1fr_1fr_1fr_auto]">
            <Input aria-label={t("custom.name")} placeholder={t("custom.name")} value={f.name} onChange={(e) => setField(i, { name: e.target.value, ...(def?.fields.some((x) => x.key === f.key) ? {} : { key: e.target.value.toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_|_$/g, "") }) })} />
            <Input aria-label={t("custom.field_key")} dir="ltr" value={f.key} onChange={(e) => setField(i, { key: e.target.value })} />
            <Select aria-label={t("custom.type")} value={f.type} onChange={(e) => setField(i, { type: e.target.value })}>{metafieldTypes.map((x) => <option key={x} value={x}>{typeLabel(t, x)}</option>)}</Select>
            <div className="flex items-center gap-2">
              <label className="flex items-center gap-1 text-xs"><input type="checkbox" checked={f.required} onChange={(e) => setField(i, { required: e.target.checked })} />{t("custom.required")}</label>
              {fields.length > 1 && <button type="button" aria-label={t("common.remove")} onClick={() => setFields(fields.filter((_, j) => j !== i))}>✕</button>}
            </div>
          </div>
        ))}
        <Button variant="plain" onClick={() => setFields([...fields, { key: "", name: "", type: "single_line_text", required: false, validations: {} }])}>+ {t("custom.add_field")}</Button>
      </div>
      <Field label={t("custom.display_name")}>
        <Select value={display} onChange={(e) => setDisplay(e.target.value)}>{fields.filter((f) => f.key).map((f) => <option key={f.key} value={f.key}>{f.name || f.key}</option>)}</Select>
      </Field>
    </Modal>
  );
}

// ---------- entries (Content > Metaobjects > type) ----------

type Entry = { id: string; handle: string; display_name: string; fields: Record<string, unknown>; status: string; version: number };

export function MetaobjectEntries() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const { type } = useParams({ strict: false }) as { type: string };
  const qc = useQueryClient();
  const defs = useQuery({ queryKey: ["store", id, "metaobject-definitions"], enabled: !!id,
    queryFn: () => api<{ data: MODef[] }>(storePath(id!, "/metaobject-definitions")) });
  const def = defs.data?.data.find((d) => d.type === type);
  const entries = useQuery({ queryKey: ["store", id, "metaobjects", type], enabled: !!id,
    queryFn: () => api<{ data: Entry[] }>(storePath(id!, `/metaobjects?type=${encodeURIComponent(type)}&limit=250`)) });
  const [editing, setEditing] = useState<Entry | "new" | null>(null);
  const del = useMutation({
    mutationFn: (e: Entry) => api(storePath(id!, `/metaobjects/${e.id}`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "metaobjects", type] }),
  });
  return (
    <Page sticky title={def?.name ?? type} back={<Link to="/store/$handle/storefront/custom-content" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>}
      actions={<Button variant="primary" onClick={() => setEditing("new")}>{t("custom.add_entry")}</Button>} narrow>
      <Card>
        {entries.isPending ? <Skeleton /> : entries.data?.data.length === 0 ? <p className="text-sm text-stone-500">{t("custom.no_entries")}</p> : (
          <ul className="-m-5 divide-y divide-stone-100">
            {entries.data?.data.map((e) => (
              <li key={e.id} className="flex items-center gap-3 px-4 py-2.5 text-sm">
                <button type="button" className="min-w-0 flex-1 text-start" onClick={() => setEditing(e)}>
                  <div className="font-medium">{e.display_name}</div><div className="text-xs text-stone-500" dir="ltr">{e.handle}</div>
                </button>
                {e.status === "draft" && <Badge>{t("status.draft")}</Badge>}
                <Button variant="plain" aria-label={t("common.delete")} onClick={async () => { if (await confirmDialog({ title: `${t("common.delete")} ${e.display_name}?`, confirmLabel: t("common.delete"), tone: "critical" })) del.mutate(e); }}>✕</Button>
              </li>
            ))}
          </ul>
        )}
      </Card>
      {editing && def && <EntryModal def={def} entry={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
    </Page>
  );
}

function EntryModal({ def, entry, onClose }: { def: MODef; entry: Entry | null; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const asDefs: Definition[] = def.fields.map((f) => ({ id: f.key, owner_type: "metaobject", namespace: "fields", key: f.key, name: f.name + (f.required ? " *" : ""),
    description: "", type: f.type, validations: f.validations ?? {}, pinned_position: null, storefront_access: true, version: 0 }));
  const [drafts, setDrafts] = useState<MetaDrafts>(() => Object.fromEntries(def.fields.map((f) => [`fields.${f.key}`, draftOf(f.type, entry?.fields[f.key])])));
  const [handleV, setHandle] = useState(entry?.handle ?? "");
  const [draft, setDraft] = useState(entry?.status === "draft");
  const save = useMutation({
    mutationFn: () => {
      const fields: Record<string, unknown> = {};
      for (const f of def.fields) fields[f.key] = toValue(f.type, drafts[`fields.${f.key}`] ?? "");
      const body = { type: def.type, handle: handleV, fields, status: draft ? "draft" : "active", version: entry?.version ?? 0 };
      return entry ? api(storePath(id!, `/metaobjects/${entry.id}`), { method: "PUT", body }) : api(storePath(id!, "/metaobjects"), { body });
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "metaobjects", def.type] }); qc.invalidateQueries({ queryKey: ["store", id, "metaobject-definitions"] }); onClose(); },
  });
  return (
    <Modal open variant="sheet" title={entry?.display_name ?? t("custom.add_entry")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {save.error && <Banner tone="critical">{save.error.message}</Banner>}
      <div className="-m-5"><MetafieldsCard definitions={asDefs} drafts={drafts} onChange={setDrafts} /></div>
      <Field label={t("custom.handle")} optional><Input dir="ltr" value={handleV} onChange={(e) => setHandle(e.target.value)} /></Field>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={draft} onChange={(e) => setDraft(e.target.checked)} />{t("status.draft")}</label>
    </Modal>
  );
}
