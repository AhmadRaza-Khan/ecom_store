import { defineCollection } from "astro:content";
import { z } from "astro/zod";
import { glob } from "astro/loaders";
import { docsLoader, i18nLoader } from "@astrojs/starlight/loaders";
import { docsSchema, i18nSchema } from "@astrojs/starlight/schema";

// The blog (specs 04 §8): Markdown in src/content/blog/<lang>/<slug>.md.
// No posts yet, so no blog pages are built and nothing links to /blog.
const blog = defineCollection({
  loader: glob({ pattern: "**/*.md", base: "./src/content/blog" }),
  schema: z.object({
    title: z.string(),
    description: z.string(),
    date: z.coerce.date(),
    lang: z.enum(["en", "ar"]),
    draft: z.boolean().default(false),
  }),
});

// The theme docs (specs 33) and the merchant help center (specs-v2/59):
// Starlight pages in src/content/docs/{docs,help}/ (English) and
// src/content/docs/ar/{docs,help}/ (Arabic). `updated` on an English page and
// `translated` on its Arabic copy drive the "translation pending" banner.
// Help articles list `related` articles (slugs under /help) and show
// `updated` as "Last updated".
const docs = defineCollection({
  loader: docsLoader(),
  schema: docsSchema({
    extend: z.object({
      updated: z.coerce.date().optional(),
      translated: z.coerce.date().optional(),
      related: z.array(z.string()).optional(),
    }),
  }),
});

// Starlight UI wording (src/content/i18n/<lang>.json).
const i18n = defineCollection({ loader: i18nLoader(), schema: i18nSchema() });

export const collections = { blog, docs, i18n };
