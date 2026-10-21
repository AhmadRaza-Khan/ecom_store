---
title: Porting a Sooquna theme
description: A checklist for bringing an Online Store 2.0 theme to Sooquna.
---

Sooquna follows Sooquna's theme structure, so most of an Online Store 2.0 theme (Dawn and the themes built on it) works after a few changes. Work through this list, then use the [compatibility matrix](/docs/migrating/compatibility) for anything else your theme uses.

## Checklist

1. **Upload the theme** in **Storefront › Themes** as a `.zip`. Fix the errors the [theme check](/docs/best-practices/theme-check) reports; most are invalid JSON or unknown setting types.
2. **Replace `include` with `render`**, and pass the variables each snippet uses. `include` isn't supported.
3. **Review escaping.** Output is [escaped by default](/docs/liquid/autoescape). Search for filters applied to rich text (`product.description | truncatewords`, `| replace`) and for markup built with `append`, and fix them as the page explains.
4. **Split mixed `and`/`or` conditions.** Sooquna checks them left to right.
5. **Fonts.** `font_picker` and `font_face` do nothing: self-host the theme's fonts in `assets/` ([Fonts](/docs/settings/fonts)).
6. **Colour settings** give hex strings: replace `settings.color.red` and similar with the [`color_*` filters](/docs/liquid/filters#color).
7. **Remove customer templates.** `templates/customers/*` aren't used; account pages are drawn by Sooquna. Keep links to `routes.account_*_url`.
8. **Remove app blocks** (`@app`) and app embeds; use Sooquna's built-in [store features](/docs/storefront/store-features) instead (wishlist, reviews, back in stock…).
9. **Add Arabic.** Add `locales/ar.json`, set `dir` on `<html>`, and switch physical CSS to logical properties ([RTL guide](/docs/best-practices/rtl-arabic)).
10. **Check every template in the preview**, in both languages, at phone width. Liquid errors show in place.

## What usually works unchanged

JSON templates, sections and section groups, theme blocks and `content_for`, schemas and presets, `render`, `paginate`, `form`, `section`, `t` with plurals, money filters, `image_url` and `image_tag`, the cart AJAX API, the section rendering API, predictive search, product recommendations, collection filters with the same URL parameters, and `window.Sooquna` (an alias of `window.Sooquna`).

Next: [Differences](/docs/migrating/differences), and a worked example: [porting a Dawn section](/docs/migrating/porting-a-dawn-section).
