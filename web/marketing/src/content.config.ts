import { defineCollection, z } from "astro:content";
import { glob } from "astro/loaders";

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

export const collections = { blog };
