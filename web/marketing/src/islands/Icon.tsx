import { h } from "preact";
import { directional, icons, type IconName } from "../lib/icons";

/** Lucide icon for islands (same set as components/Icon.astro). */
export function Icon({ name, size = 16 }: { name: IconName; size?: number }) {
  const node = icons[name] as unknown as [string, Record<string, string>][];
  return (
    <svg xmlns="http://www.w3.org/2000/svg" width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor"
      stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={directional.has(name) ? "flip" : undefined}>
      {node.map(([tag, attrs], i) => h(tag, { key: i, ...attrs }))}
    </svg>
  );
}
