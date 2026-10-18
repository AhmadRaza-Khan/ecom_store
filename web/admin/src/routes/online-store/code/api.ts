// The theme code editor's API (specs 19 §5) and its types.
import { api, API_URL, ApiError, storePath } from "../../../lib/api";
import { accessToken } from "../../../lib/auth";

export type Problem = { path: string; line?: number; severity: "error" | "warning"; message: string };
export type FileInfo = { path: string; size: number; sha: string; updated_at: string; modified: boolean };
export type OpenedFile = { path: string; content: string; sha: string; updated_at: string; updated_by: string; problems: Problem[] };
export type SaveResult = { sha: string; problems: Problem[] };
export type Version = { id: string; sha: string; size: number; author: string; created_at: string; current: boolean };
export type Reference = { path?: string; line?: number; page?: string; text: string };
export type Snapshot = { id: string; name: string; automatic: boolean; files: number; author: string; created_at: string };
export type Editor = { user_id: string; name: string; file: string; at: string };
export type Theme = { id: string; name: string; role: "main" | "unpublished" | "development"; version: number };
export type SpecItem = { name: string; summary: string; syntax?: string; deprecated?: string };
export type LiquidSpec = { tags: SpecItem[]; filters: SpecItem[]; objects: { name: string; summary: string; properties?: SpecItem[] }[] };

// Conflict: someone saved the file after it was opened here.
export type Conflict = { path: string; sha: string; content: string; author: string; updated_at: string; deleted: boolean };
export const conflictOf = (e: unknown): Conflict | null =>
  e instanceof ApiError && e.code === "theme_file_conflict" ? (e.body as unknown as Conflict) : null;

export function codeApi(storeId: string, themeId: string) {
  const base = storePath(storeId, `/themes/${themeId}`);
  const q = (p: string) => encodeURIComponent(p);
  return {
    theme: () => api<Theme>(base),
    files: () => api<{ data: FileInfo[] }>(`${base}/files`).then((r) => r.data),
    open: (path: string) => api<OpenedFile>(`${base}/code/file?path=${q(path)}`),
    save: (path: string, content: string, baseSha: string) =>
      api<SaveResult>(`${base}/code/file`, { method: "PUT", body: { path, content, base_sha: baseSha } }),
    create: (path: string, content: string) =>
      api<SaveResult>(`${base}/code/file`, { method: "PUT", body: { path, content, create: true } }),
    remove: (path: string) => api(`${base}/code/file?path=${q(path)}`, { method: "DELETE" }),
    rename: (path: string, newPath: string) => api(`${base}/code/rename`, { body: { path, new_path: newPath } }),
    versions: (path: string) => api<{ data: Version[] }>(`${base}/code/versions?path=${q(path)}`).then((r) => r.data),
    version: (path: string, id: string) => api<{ content: string }>(`${base}/code/versions/${id}?path=${q(path)}`).then((r) => r.content),
    restoreVersion: (path: string, id: string) => api<SaveResult>(`${base}/code/versions/${id}/restore`, { body: { path } }),
    check: () => api<{ problems: Problem[] }>(`${base}/check`, { method: "POST" }).then((r) => r.problems),
    checkFile: (path: string, content: string, signal?: AbortSignal) =>
      api<{ problems: Problem[] }>(`${base}/check/file`, { body: { path, content }, signal }).then((r) => r.problems),
    references: (target: string) => api<{ data: Reference[] }>(`${base}/references?target=${q(target)}`).then((r) => r.data),
    snapshots: () => api<{ data: Snapshot[] }>(`${base}/snapshots`).then((r) => r.data),
    createSnapshot: (name: string) => api<Snapshot>(`${base}/snapshots`, { body: { name } }),
    restoreSnapshot: (id: string) => api(`${base}/snapshots/${id}/restore`, { method: "POST" }),
    presence: (file: string, leaving = false) => api<{ data: Editor[] }>(`${base}/presence`, { body: { file, leaving } }).then((r) => r.data),
    preview: () => api<{ url: string }>(`${base}/preview`, { method: "POST" }),
    publish: () => api<Theme>(`${base}/publish`, { method: "POST" }),
    spec: () => api<LiquidSpec>(storePath(storeId, "/liquid/spec.json")),
    // Assets go up as the raw body (images, fonts, media up to 20 MB).
    upload: async (file: File): Promise<FileInfo> => {
      const res = await fetch(`${API_URL}${base}/assets?name=${q(file.name)}`, {
        method: "POST", body: file,
        headers: { Authorization: `Bearer ${await accessToken()}`, "Content-Type": file.type || "application/octet-stream" },
      });
      const body = await res.json().catch(() => ({}));
      if (!res.ok) throw new ApiError(res.status, body);
      return body as FileInfo;
    },
  };
}
export type CodeApi = ReturnType<typeof codeApi>;

// The theme's folders, in the order the tree shows them.
export const FOLDERS = ["layout", "templates", "sections", "blocks", "snippets", "custom_pages", "assets", "config", "locales"] as const;
export type Folder = (typeof FOLDERS)[number];
export const folderOf = (p: string) => (p.includes("/") ? (p.split("/")[0] as Folder) : null);

const BINARY = /\.(png|jpe?g|gif|webp|avif|ico|woff2?|ttf|otf|mp4|webm|pdf)$/i;
export const isBinary = (p: string) => BINARY.test(p);
export const REQUIRED = new Set(["layout/theme.liquid", "config/settings_schema.json", "templates/index.json", "templates/index.liquid"]);

// Actor names are "Name <email>" (or "<email>" without a name): show the name, else the email.
export const personName = (raw: string) => {
  const m = /^(.*?)\s*<([^>]*)>\s*$/.exec(raw ?? "");
  return (m ? m[1] || m[2] : raw ?? "").trim();
};
export const initial = (raw: string) => (personName(raw).match(/[\p{L}\p{N}]/u)?.[0] ?? "?").toUpperCase();
