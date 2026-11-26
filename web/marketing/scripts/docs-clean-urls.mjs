// The site builds with build.format "file" (pricing.html served at /pricing),
// and Starlight then writes docs and help links as /docs/x.html and
// /help/x.html. This integration rewrites them to /docs/x and /help/x after the build (Pagefind has already indexed the
// files by then), so canonical URLs, hreflang, the sidebar and pagination
// all use the same clean URLs as the rest of sooquna.com. Search results
// still say .html; Caddy redirects those (deploy/caddy/marketing.caddy).
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const attr = /(\s(?:href|content|value)=")((?:https?:\/\/[^/"]+)?\/(?:ar\/)?(?:docs|help)(?:\/[^"#?]*)?)\.html([#?][^"]*)?"/g;

async function list(dir, out = []) {
  let entries;
  try {
    entries = await readdir(dir, { withFileTypes: true });
  } catch {
    return out; // no Arabic docs, for example
  }
  for (const e of entries) {
    const p = join(dir, e.name);
    if (e.isDirectory()) await list(p, out);
    else if (p.endsWith(".html")) out.push(p);
  }
  return out;
}

export default function docsCleanURLs() {
  return {
    name: "sooquna:docs-clean-urls",
    hooks: {
      "astro:build:done": async ({ dir, logger }) => {
        const root = fileURLToPath(dir);
        // Each area's home page (docs.html, ar/help.html…) sits beside its folder.
        const pages = [];
        for (const area of ["docs", "ar/docs", "help", "ar/help"]) pages.push(...(await list(join(root, area))), join(root, `${area}.html`));
        let files = 0;
        for (const f of pages) {
          let src;
          try {
            src = await readFile(f, "utf8");
          } catch {
            continue;
          }
          const out = src.replace(attr, '$1$2$3"');
          if (out !== src) {
            await writeFile(f, out);
            files++;
          }
        }
        logger.info(`clean docs and help URLs in ${files} pages`);
      },
    },
  };
}
