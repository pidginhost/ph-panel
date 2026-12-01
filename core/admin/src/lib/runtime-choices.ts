import type { Runtime } from "./api/admin";

export function buildRuntimeChoices(
  rows: Pick<Runtime, "name" | "version">[],
): Record<string, string[]> {
  const choices: Record<string, string[]> = {};
  for (const row of rows) {
    if (!row.name || !row.version) continue;
    if (!choices[row.name]) choices[row.name] = [];
    if (!choices[row.name].includes(row.version)) {
      choices[row.name].push(row.version);
    }
  }
  for (const versions of Object.values(choices)) {
    versions.sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
  }
  return choices;
}
