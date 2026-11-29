// Online store content (specs 21): pages, blogs, menus, redirects,
// policies, preferences and form submissions.

export type ContentPage = {
  id: string; title: string; handle: string; body_html: string; template_suffix: string; custom_page_name: string;
  visible: boolean; published_at: string | null; publish_at: string | null; unpublish_at?: string | null; seo_title: string; seo_description: string;
  author: string; created_at: string; updated_at: string; version: number;
};

export type Blog = {
  id: string; title: string; handle: string; comments: "disabled" | "moderated" | "auto_published"; template_suffix: string;
  seo_title: string; seo_description: string; articles_count: number; version: number;
};

export type Article = {
  id: string; blog_id: string; blog_title: string; blog_handle: string; title: string; handle: string; author: string;
  body_html: string; summary_html: string; image_asset_id: string | null; image_url?: string; image_alt: string; tags: string[];
  template_suffix: string; visible: boolean; published_at: string | null; publish_at: string | null; unpublish_at?: string | null; seo_title: string;
  seo_description: string; comments_count: number; created_at: string; updated_at: string; version: number;
};

export type Comment = {
  id: string; article_id: string; article_title: string; author: string; email: string; body: string;
  status: "pending" | "published" | "spam" | "removed"; spam_score: number; created_at: string;
};

export type LinkType = "home" | "catalog" | "collections" | "search" | "product" | "collection" | "page" | "blog" | "article" | "policy" | "custom_page" | "url";
export type MenuItem = { id: string; title: string; type: LinkType; ref?: string; url?: string; items: MenuItem[]; href?: string; missing?: boolean };
export type Menu = { id: string; handle: string; title: string; items: MenuItem[]; updated_at: string; version: number };
export type LinkTarget = { type: LinkType; ref: string; title: string; url: string };

export type Redirect = { id: string; path: string; target: string; kind: 301 | 302; force: boolean; automatic: boolean; created_at: string };

export type Policy = { kind: string; handle: string; title: string; body_html: string; updated_at: string; version: number };

export type Preferences = {
  home_title: string; home_description: string; share_image_asset_id: string | null; share_image_url?: string;
  password_enabled: boolean; password_set: boolean; password_message: string; spam_protection: boolean;
  blocked_countries: string[]; verification_tags: Record<string, string>; launched: boolean; version: number;
};

export type Submission = {
  id: string; form_type: string; name: string; email: string; phone: string; body: string; fields: Record<string, string>;
  page_url: string; spam_score: number; created_at: string; read_at: string | null;
};

// Visibility the way the editors show it.
export type Visibility = "visible" | "hidden" | "scheduled";
export const visibilityOf = (x: { visible: boolean; publish_at: string | null }): Visibility =>
  x.visible ? "visible" : x.publish_at ? "scheduled" : "hidden";

// toLocalInput / fromLocalInput convert for <input type="datetime-local">.
export const toLocalInput = (iso: string | null) => {
  if (!iso) return "";
  const d = new Date(iso);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
};
export const fromLocalInput = (v: string) => (v ? new Date(v).toISOString() : null);
