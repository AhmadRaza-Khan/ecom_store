// Stars: a 1–5 star rating, shared by the theme store and the App Store.
// The stars are decorative; pass label to say the rating to screen readers.
import { Star } from "lucide-react";

export function Stars({ rating, size = "size-3.5", label }: { rating: number; size?: string; label?: string }) {
  return (
    <span className="inline-flex" role={label ? "img" : undefined} aria-label={label} aria-hidden={label ? undefined : true}>
      {[1, 2, 3, 4, 5].map((i) => <Star key={i} aria-hidden className={`${size} ${i <= Math.round(rating) ? "fill-amber-400 text-amber-400" : "text-stone-300"}`} />)}
    </span>
  );
}
