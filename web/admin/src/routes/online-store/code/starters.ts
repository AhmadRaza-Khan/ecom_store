// "Add file": what each folder accepts and the starter content (specs 19 §1).
import type { Folder } from "./api";

export const TEMPLATE_TYPES = ["product", "collection", "page", "blog", "article", "cart", "search", "list-collections", "404", "index", "password"] as const;

// Same rules as the server (themepkg dirs); the user types only the name.
const nameRe = /^[a-z0-9_-]{1,60}$/;
const blockRe = /^_?[a-z0-9_-]{1,60}$/;
const pageRe = /^[a-z0-9-]{1,60}$/;
const assetRe = /^[A-Za-z0-9_.-]{1,120}\.(css|js|json|svg|txt|liquid)$/;
const localeRe = /^[a-z]{2}(-[A-Z]{2})?(\.default)?(\.schema)?$/;

export type NewFile = { folder: Folder; name: string; templateType?: string; format?: "json" | "liquid" };

// pathFor builds the full path, or null when the name isn't allowed.
export function pathFor(f: NewFile): string | null {
  const n = f.name.trim();
  switch (f.folder) {
    case "layout": case "snippets": return nameRe.test(n) ? `${f.folder}/${n}.liquid` : null;
    case "sections": return nameRe.test(n) ? `sections/${n}.${f.format === "json" ? "json" : "liquid"}` : null;
    case "blocks": return blockRe.test(n) ? `blocks/${n}.liquid` : null;
    case "custom_pages": return pageRe.test(n) ? `custom_pages/${n}.liquid` : null;
    case "templates": {
      if (!f.templateType || (n && !nameRe.test(n))) return null;
      return `templates/${f.templateType}${n ? `.${n}` : ""}.${f.format ?? "json"}`;
    }
    case "assets": return assetRe.test(n) ? `assets/${n}` : null;
    case "locales": return localeRe.test(n) ? `locales/${n}.json` : null;
    default: return null;
  }
}

const title = (n: string) => n.replace(/[-_]+/g, " ").replace(/^\w/, (c) => c.toUpperCase()).trim() || "Untitled";

// starter returns the new file's first content. paths: the theme's files
// (a JSON template points at the main section when the theme has one).
export function starter(path: string, paths: Set<string>): string {
  const [folder, file] = [path.split("/")[0], path.split("/").slice(1).join("/")];
  const base = file.replace(/\.(liquid|json)$/, "").replace(/^_/, "");
  const name = title(base.split(".").pop() ?? base);
  switch (folder) {
    case "sections":
      if (path.endsWith(".json")) return JSON.stringify({ type: "header", name, sections: {}, order: [] }, null, 2) + "\n";
      return `<div class="section-${base}">
  {%- if section.settings.heading != blank -%}
    <h2>{{ section.settings.heading }}</h2>
  {%- endif -%}
  {% content_for 'blocks' %}
</div>

{% schema %}
{
  "name": "${name}",
  "tag": "section",
  "settings": [
    { "type": "text", "id": "heading", "label": "Heading", "default": "${name}" }
  ],
  "blocks": [{ "type": "@theme" }],
  "presets": [{ "name": "${name}" }]
}
{% endschema %}
`;
    case "blocks":
      return `<div {{ block.shopify_attributes }}>
  {{ block.settings.text }}
</div>

{% schema %}
{
  "name": "${name}",
  "settings": [
    { "type": "text", "id": "text", "label": "Text", "default": "${name}" }
  ],
  "presets": [{ "name": "${name}" }]
}
{% endschema %}
`;
    case "snippets":
      return `{%- comment -%}
  ${name}.
  Usage: {% render '${base}' %}
{%- endcomment -%}
`;
    case "custom_pages":
      return `<section class="page-width">
  <h1>{{ custom_page.title }}</h1>
  {%- if custom_page.settings.intro != blank -%}
    <div class="rte">{{ custom_page.settings.intro }}</div>
  {%- endif -%}
  {%- comment -%} When a page in Storefront › Pages uses this file, its text is page.content. {%- endcomment -%}
  {%- if page -%}
    <div class="rte">{{ page.content }}</div>
  {%- endif -%}
</section>

{% schema %}
{
  "name": "${name}",
  "settings": [
    { "type": "richtext", "id": "intro", "label": "Introduction" }
  ]
}
{% endschema %}
`;
    case "layout":
      return `<!doctype html>
<html lang="{{ request.locale.iso_code }}" dir="{% if request.locale.iso_code == 'ar' %}rtl{% else %}ltr{% endif %}">
  <head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>{{ page_title }}</title>
    {{ content_for_header }}
  </head>
  <body>
    {{ content_for_layout }}
  </body>
</html>
`;
    case "templates": {
      const type = base.split(".")[0];
      if (path.endsWith(".liquid")) return type === "page" ? "<h1>{{ page.title }}</h1>\n<div class=\"rte\">{{ page.content }}</div>\n" : "";
      const main = `main-${type}`;
      return paths.has(`sections/${main}.liquid`)
        ? JSON.stringify({ sections: { main: { type: main, settings: {} } }, order: ["main"] }, null, 2) + "\n"
        : JSON.stringify({ sections: {}, order: [] }, null, 2) + "\n";
    }
    case "locales": return "{}\n";
    case "assets":
      if (path.endsWith(".json")) return "{}\n";
      if (path.endsWith(".svg")) return '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"></svg>\n';
      return "";
    default: return "";
  }
}

// Folders where "Add file" is offered (config has fixed files).
export const CREATABLE: Folder[] = ["layout", "templates", "sections", "blocks", "snippets", "custom_pages", "assets", "locales"];
