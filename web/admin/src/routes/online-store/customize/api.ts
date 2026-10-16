// The visual theme editor's API (specs 20 §7) and its types.
import { api, storePath } from "../../../lib/api";

export type SettingOption = { value: string; label: string };
export type Setting = {
  type: string; id?: string; label?: string; default?: unknown; info?: string; content?: string;
  options?: SettingOption[]; min?: number; max?: number; step?: number; unit?: string; placeholder?: string;
};
export type BlockDef = { type: string; name?: string; limit?: number; settings?: Setting[]; capability?: string };
export type Preset = { name: string; settings?: Record<string, unknown>; blocks?: PresetBlock[] };
export type PresetBlock = { type: string; settings?: Record<string, unknown>; blocks?: PresetBlock[]; static?: boolean; id?: string };
export type Schema = {
  name?: string; tag?: string; class?: string; limit?: number; settings?: Setting[]; blocks?: BlockDef[]; max_blocks?: number;
  presets?: Preset[]; enabled_on?: { templates?: string[]; groups?: string[] }; disabled_on?: { templates?: string[]; groups?: string[] };
  capability?: string; // store feature (specs 39): hidden while it is off
};
export type SettingsGroup = { name: string; settings: Setting[]; capability?: string };

export type BlockData = { type: string; settings?: Record<string, unknown>; disabled?: boolean; blocks?: Record<string, BlockData>; block_order?: string[]; static?: boolean };
export type SectionData = { type: string; settings?: Record<string, unknown>; disabled?: boolean; blocks?: Record<string, BlockData>; block_order?: string[] };
export type TemplateDoc = { name?: string; type?: string; layout?: unknown; wrapper?: string; sections: Record<string, SectionData>; order: string[] };
export type SettingsData = { current?: Record<string, unknown> | string; presets?: Record<string, Record<string, unknown>> };

export type EditorTemplate = { path: string; kind: "template" | "custom_page"; type: string; suffix?: string; json: boolean };
export type EditorState = {
  theme: { id: string; name: string; role: "main" | "unpublished" | "development"; version: number };
  template: string;
  templates: EditorTemplate[];
  groups: string[];
  files: Record<string, unknown>;
  sections: Record<string, Schema>;
  blocks: Record<string, Schema>;
  settings_schema: SettingsGroup[] | null;
  draft: { version: number; files: string[]; updated_by?: string; updated_at?: string; stale: boolean };
  design_token: string;
  can_edit_code: boolean;
  locales: string[];
  features: Record<string, boolean>;
};
export type Op = { op: "set" | "add" | "remove" | "move"; file: string; path: string; from?: string; value?: unknown };
export type DraftResult = { version: number; files: Record<string, unknown>; notice?: string };
export type LinkTarget = { type: string; ref: string; title: string; url: string };

export function editorApi(storeId: string, themeId: string) {
  const base = storePath(storeId, `/themes/${themeId}`);
  return {
    state: (template: string) => api<EditorState>(`${base}/editor/state?template=${encodeURIComponent(template)}`),
    draft: (version: number, ops: Op[]) => api<DraftResult>(`${base}/editor/draft`, { method: "PUT", body: { version, ops } }),
    discard: () => api(`${base}/editor/draft`, { method: "DELETE" }),
    save: () => api<{ files: string[] }>(`${base}/editor/save`, { method: "POST" }),
    publish: () => api(`${base}/publish`, { method: "POST" }),
    createTemplate: (type: string, suffix: string, from: string) => api<{ path: string }>(`${base}/templates`, { body: { type, suffix, from } }),
    shareLink: () => api<{ url: string; expires_at: string }>(`${base}/preview-links`, { method: "POST" }),
    links: (type: string, q: string) => api<{ data: LinkTarget[] }>(storePath(storeId, `/link-picker/search?type=${type}&q=${encodeURIComponent(q)}`)).then((r) => r.data),
    menus: () => api<{ data: { handle: string; title: string }[] }>(storePath(storeId, "/menus")).then((r) => r.data),
    files: (q: string) => api<{ data: FileAsset[] }>(storePath(storeId, `/files?${new URLSearchParams({ q })}`)).then((r) => r.data),
    file: (id: string) => api<FileAsset>(storePath(storeId, `/files/${id}`)),
  };
}
export type EditorApi = ReturnType<typeof editorApi>;
export type FileAsset = { id: string; kind: string; filename: string; content_type: string; alt: string; status: string; url?: string; variants: { width: number; format: string; url: string }[] };
