import { beforeEach, describe, expect, it, vi } from "vitest";
import { useTableStore } from "./table.store";

const api = vi.hoisted(() => ({ getTableData: vi.fn(), updateRow: vi.fn(), deleteRows: vi.fn(), insertRow: vi.fn() }));
vi.mock("../lib/client", () => ({ getDatabaseAPI: () => api }));

const result = (rows: Record<string, unknown>[]) => ({
  columns: [{ name: "id" }, { name: "email" }],
  rows,
  total_rows: rows.length,
  primary_key_columns: ["id"],
});
function deferred() {
  let resolve!: (value: ReturnType<typeof result>) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<ReturnType<typeof result>>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}
const first = { id: 1, email: "a" };
const second = { id: 2, email: "b" };
const store = () => useTableStore.getState();

describe("table rows", () => {
  beforeEach(() => {
    store().reset();
    api.getTableData.mockReset();
    api.updateRow.mockReset().mockResolvedValue(undefined);
    api.deleteRows.mockReset().mockResolvedValue(undefined);
    api.insertRow.mockReset().mockResolvedValue(undefined);
  });

  it.each(["answers", "fails"])("ignores a table that %s after another one was opened", async (outcome) => {
    const late = deferred();
    api.getTableData.mockReturnValueOnce(late.promise).mockResolvedValueOnce(result([{ id: 900 }]));
    const logs = store().openTable("db", "logs");
    await store().openTable("db", "orders");
    if (outcome === "answers") late.resolve(result([first]));
    else late.reject(new Error("timeout"));
    await logs;

    expect(store().rows).toEqual([{ id: 900 }]);
    expect(store().error).toBeNull();
  });

  it("ignores an older sort that answers last", async () => {
    api.getTableData.mockResolvedValueOnce(result([first, second]));
    await store().openTable("db", "users");
    const late = deferred();
    api.getTableData.mockReturnValueOnce(late.promise).mockResolvedValueOnce(result([second, first]));
    const older = store().applySort("email");
    await store().applySort("email");
    late.resolve(result([first, second]));
    await older;

    expect(store().rows).toEqual([second, first]);
    expect(store().isLoading).toBe(false);
  });

  it("does not offer the previous table's rows while the next one loads", async () => {
    api.getTableData.mockResolvedValueOnce(result([first]));
    await store().openTable("db", "logs");
    api.getTableData.mockReturnValueOnce(new Promise(() => {}));
    void store().openTable("db", "orders");
    store().selectAllRows();
    await store().deleteSelectedRows();

    expect(api.deleteRows).not.toHaveBeenCalled();
  });

  it("saves an edit to the row it was made in after the rows move", async () => {
    api.getTableData.mockResolvedValueOnce(result([first, second])).mockResolvedValue(result([second, first]));
    await store().openTable("db", "users");
    store().setEdit(0, "email", "new-for-user-1");
    await store().applySort("email");
    await store().commitEdits();

    expect(api.updateRow.mock.calls).toEqual([["db", "users", { id: 1 }, { email: "new-for-user-1" }]]);
    expect(store().pendingEdits).toEqual({});
  });

  it("drops the selection when the rows move", async () => {
    api.getTableData.mockResolvedValueOnce(result([first, second])).mockResolvedValue(result([second, first]));
    await store().openTable("db", "users");
    store().toggleRowSelection(0);
    await store().refresh();

    expect(store().selectedRows.size).toBe(0);
  });

  it("forgets edits to a deleted row", async () => {
    api.getTableData.mockResolvedValueOnce(result([first, second])).mockResolvedValue(result([second]));
    await store().openTable("db", "users");
    store().setEdit(0, "email", "x");
    store().setEdit(1, "email", "y");
    store().toggleRowSelection(0);
    await store().deleteSelectedRows();
    await store().commitEdits();

    expect(api.deleteRows).toHaveBeenCalledWith("db", "users", [{ id: 1 }]);
    expect(api.updateRow.mock.calls).toEqual([["db", "users", { id: 2 }, { email: "y" }]]);
  });
});
