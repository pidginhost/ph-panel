// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { DataGrid } from "./DataGrid";
import { useTableStore } from "../../stores/table.store";

// jsdom has no layout, so the real virtualizer would render no rows.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: ({ count }: { count: number }) => ({
    getTotalSize: () => count * 32,
    getVirtualItems: () => Array.from({ length: count }, (_, index) => ({ index, size: 32, start: index * 32 })),
  }),
}));

afterEach(() => {
  useTableStore.getState().reset();
  vi.unstubAllGlobals();
});

it("closes an open cell when the rows under it change", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const users = [{ id: 1, email: "a" }, { id: 2, email: "b" }];
  useTableStore.setState({ columns: [{ name: "id" }, { name: "email" }] as never, rows: users, primaryKeyColumns: ["id"] });
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  await act(async () => root.render(<DataGrid />));
  const cell = [...host.querySelectorAll("div")].find((el) => el.childElementCount === 0 && el.textContent === "a");
  await act(async () => cell?.dispatchEvent(new MouseEvent("dblclick", { bubbles: true })));
  expect(host.querySelector("input")?.value).toBe("a");

  await act(async () => useTableStore.setState({ rows: [...users].reverse() }));
  expect(host.querySelector("input")).toBeNull();
  expect(useTableStore.getState().pendingEdits).toEqual({});

  await act(async () => useTableStore.getState().setEdit(1, "email", "new-for-user-1"));
  await act(async () => useTableStore.setState({ rows: users }));
  expect(host.textContent).toContain("1new-for-user-1");
  await act(async () => root.unmount());
  host.remove();
});
