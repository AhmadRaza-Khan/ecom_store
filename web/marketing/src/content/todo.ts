// Content only Sooquna can supply (marketing_site.md "Open items"). In
// development the placeholder shows on the page; production builds fail
// while any remain (scripts/check-content.mjs scans dist/).
export const TODO = "TODO(ahmad)";
export const todo = (what: string) => `${TODO}: ${what}`;
export const isTodo = (v: string) => v.startsWith(TODO);
