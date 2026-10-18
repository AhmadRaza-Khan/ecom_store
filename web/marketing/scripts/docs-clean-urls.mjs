// The site builds with build.format "file" (pricing.html served at /pricing),
// and Starlight then writes docs links as /docs/x.html. This integration
// rewrites them to /docs/x after the build (Pagefind has already indexed the
// files by then), so canonical URLs, hreflang, the sidebar and pagination
// all use the same clean URLs as the rest of sooquna.com. Search results
// still say .html; Caddy redirects those (deploy/caddy/marketing.caddy).
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const attr = /(\s(?:href|content|value)=")((?:https?:\/\/[^/"]+)?\/(?:ar\/)?docs(?:\/[^"#?]*)?)\.html([#?][^"]*)?"/g;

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
        // The docs home pages are docs.html and ar/docs.html, beside their folders.
        const pages = [...(await list(join(root, "docs"))), ...(await list(join(root, "ar/docs"))), join(root, "docs.html"), join(root, "ar/docs.html")];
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
        logger.info(`clean docs URLs in ${files} pages`);
      },
    },
  };
}
