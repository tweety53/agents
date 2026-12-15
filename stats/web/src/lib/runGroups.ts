import type { RoleEntry } from "../api";

/** Each role's pipeline-stage group and the groups in the roles table's order (GET /api/v1/roles). */
export type RoleGroups = { groupOf: Map<string, string>; order: string[] };

export function roleGroups(entries: RoleEntry[]): RoleGroups {
  const groupOf = new Map<string, string>();
  const order: string[] = [];
  for (const e of entries) {
    if (e.role === "main") continue;
    groupOf.set(e.role, e.group);
    if (!order.includes(e.group)) order.push(e.group);
  }
  // An unrecorded pipeline-fix agent names its loop, not a table row: it groups with the loop's roles.
  const fixGroup = groupOf.get("loop-fix");
  if (fixGroup) groupOf.set("pipeline-fix", fixGroup);
  return { groupOf, order };
}

/** `rows` under one heading per stage group, in the table's order; a role the table lacks goes under "Other". Empty groups are dropped. */
export function groupByStage<T extends { role: string }>(rows: T[], groups: RoleGroups): { name: string; rows: T[] }[] {
  return [...groups.order, "Other"]
    .map((name) => ({ name, rows: rows.filter((r) => (groups.groupOf.get(r.role) ?? "Other") === name) }))
    .filter((g) => g.rows.length > 0);
}
