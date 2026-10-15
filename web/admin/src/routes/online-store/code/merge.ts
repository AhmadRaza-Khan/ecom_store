// Three-way merge for save conflicts (specs 19 §2): base = what this editor
// opened, mine = its unsaved text, theirs = what was saved meanwhile.
import { diff3Merge } from "node-diff3";

export type MergeOutcome = { text: string; conflicts: number };

export function merge3(base: string, mine: string, theirs: string, labels: { mine: string; theirs: string }): MergeOutcome {
  const split = (s: string) => s.split("\n");
  const regions = diff3Merge(split(mine), split(base), split(theirs), { excludeFalseConflicts: true });
  const out: string[] = [];
  let conflicts = 0;
  for (const r of regions) {
    if (r.ok) out.push(...r.ok);
    else if (r.conflict) {
      conflicts++;
      out.push(`<<<<<<< ${labels.mine}`, ...r.conflict.a, "=======", ...r.conflict.b, `>>>>>>> ${labels.theirs}`);
    }
  }
  return { text: out.join("\n"), conflicts };
}

export const hasMarkers = (s: string) => /^(<{7}|={7}|>{7})( |$)/m.test(s);
