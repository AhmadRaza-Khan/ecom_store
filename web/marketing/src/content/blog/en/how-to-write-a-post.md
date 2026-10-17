---
title: "How to write a post"
description: "The format of a blog post on sooquna.com."
date: 2026-10-17
lang: en
draft: true
---

Posts are Markdown files in `src/content/blog/<lang>/<slug>.md` with the front
matter above. Drafts (`draft: true`) are never built. `/blog` and its posts
appear once the first published post exists; add a "Blog" link to the footer
(`src/components/Footer.astro`) at the same time.
