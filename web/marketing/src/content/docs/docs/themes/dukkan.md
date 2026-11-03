---
title: Dukkan
description: Sooquna's dense, practical theme for electronics, accessories and large catalogues.
---

**Dukkan** (دكان, a shop) is built for catalogues people search and compare: electronics, phone and computer accessories, and general retail with many products. The layout is dense but readable, and price, stock and specifications are always in view. Like [Sahil](/docs/themes/sahil), it's designed Arabic-first and works right to left on every template.

Add it from **Online Store › Themes › Add theme**, check it in the preview, then publish it.

## What makes it different

- **Search bar and mega menu.** The header has a wide search bar with suggestions as customers type. Below it, a row of menu links opens a full-width panel with columns for each sub-menu, and a third menu level shows as links under each column. You can add a picture to one menu item's panel under the header settings.
- **Compact product cards.** Product on a light background, name, the first lines of its spec table, price with the sale price in red, and **In stock** or **Sold out** from your inventory. The Deal badge comes from a compare-at price, and the New badge from the publish date.
- **Filters in a sidebar.** Collection pages show the storefront filters in a sidebar on computers and as a sheet on phones, with 4 or 5 products per row. You can switch back to dropdown filters above the products.
- **Product page with tabs.** Gallery on one side and the buy box on the other, then tabs for **Overview** (the description), **Specs**, **In the box** and **Warranty**. A tab with nothing in it isn't shown.
- **Compare.** Customers tick **Compare** on up to three products, then see their spec tables side by side, with differences highlighted. Only products with a spec table can be compared. You can turn compare off under theme settings › Product cards.
- **Installments line.** Under the price, shown only when Tabby, Tamara or PayLater is switched on in **Settings › Payments**.
- **Trust and payments section.** Up to four short promises in your own words, and the logos of the payment methods you have switched on.

All of Sahil's section and block types are in Dukkan too. These include slideshow, image banner, featured collection, collection list, logo list, promo banner, FAQ, newsletter, WhatsApp button, reviews, wishlist, back-in-stock alerts and quick view. Sections and blocks you already know work the same way.

## Specifications

Add these metafields to a product (**Products › a product › Metafields**).

| Metafield | Type | Used for |
|---|---|---|
| `specs.table` | Multi-line text, one `Label: value` per line, e.g. `Battery: 8 h` | The Specs tab, the key specs on cards (the first lines) and compare |
| `specs.in_box` | Multi-line text, one item per line | The In the box tab |
| `specs.warranty` | Single line text, e.g. `1 year` | The Warranty tab and a Warranty row in the specs and compare |

Put the most important specs first: cards show the first three lines (or none, one, two or four; theme settings › Product cards). Write labels the same way on every product, for example always `Battery`, so compare can line them up. Metafields hold one language, so write them in the language most of your customers read.

## Presets and fonts

- **Electric**: white and cool grey with a strong blue. This is the default.
- **Graphite**: near-black header, menu row and footer with a white page.
- **Teal**: white with a teal accent.

There are two font pairings, each with its own Arabic font:

- Archivo, with Archivo Narrow for prices and specs, and Noto Kufi Arabic.
- Inter with IBM Plex Sans Arabic.

Prices and specs use tabular figures, so columns of numbers line up. All fonts are self-hosted and open-licensed, and Arabic pages load only the Arabic fonts they use. You can also set the deal, in stock and sale colours, the product image background, the corner radius, solid or outlined buttons, and the page width.

## Customising

Change sections, blocks, colours and type in **Customize**. For code changes, duplicate the theme first, as with Sahil.

Dukkan has its own templates and settings. Switching between Dukkan and another theme doesn't move your home page sections from one theme to the other: each theme keeps its own.

## Version

Current version: **1.0.0**. See the [changelog](/docs/changelog).
