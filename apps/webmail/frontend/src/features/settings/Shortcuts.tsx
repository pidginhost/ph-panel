// Shortcuts settings panel.
//
// Lists every keyboard shortcut currently registered with the global
// `keyboard` registry (see `@/lib/keyboard`). The panel is read-only in
// Phase 1; remapping ships in a later phase.
//
// The registry is populated lazily by features as they mount. When the
// user opens Settings before visiting Inbox or Compose, those features'
// shortcuts won't appear yet. That's acceptable for Phase 1; the table
// reflects the live registry.

import { keyboard, type KeyboardRegistration } from "@/lib/keyboard";

interface Row {
  combo: string;
  description: string;
  scope: string;
}

function toRow(r: KeyboardRegistration): Row {
  return {
    combo: r.combo,
    description: r.description,
    scope: r.scope ?? "*",
  };
}

export function Shortcuts() {
  const items = keyboard.list().map(toRow);

  return (
    <section>
      <h2 className="mb-3 text-lg font-semibold">Keyboard shortcuts</h2>
      {items.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          No shortcuts are registered yet. Open a mailbox or the composer to
          populate the list.
        </p>
      ) : (
        <table className="w-full text-sm">
          <thead>
            <tr className="border-b text-left text-xs uppercase text-muted-foreground">
              <th className="py-1 pr-3">Combo</th>
              <th className="py-1 pr-3">Action</th>
              <th className="py-1">Scope</th>
            </tr>
          </thead>
          <tbody>
            {items.map((r, i) => (
              <tr key={`${r.combo}-${r.scope}-${i}`} className="border-b">
                <td className="py-1 pr-3 font-mono">{r.combo}</td>
                <td className="py-1 pr-3">{r.description}</td>
                <td className="py-1 text-muted-foreground">{r.scope}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}
