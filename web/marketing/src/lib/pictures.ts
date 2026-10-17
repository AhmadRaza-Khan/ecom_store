import { getImage } from "astro:assets";
import type { ImageMetadata } from "astro";
import editorial from "../assets/images/hero-editorial.jpg";
import fashion from "../assets/images/store-fashion.jpg";
import beauty from "../assets/images/store-beauty.jpg";
import home from "../assets/images/store-home.jpg";
import retail from "../assets/images/store-retail.jpg";
import type { Picture } from "../content/pages";

// Placeholder photography from the design study: replace with Gulf
// merchants and products (NOTES.md). Optimised to AVIF/WebP at build.
export const pictures: Record<Picture, ImageMetadata> = { editorial, fashion, beauty, home, retail };

/** A small WebP URL for islands (storefront previews). */
export async function thumb(p: Picture, width = 480): Promise<string> {
  return (await getImage({ src: pictures[p], width, format: "webp", quality: 72 })).src;
}
