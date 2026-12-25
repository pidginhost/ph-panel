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

describe("grid mutations", () => {
  beforeEach(async () => {
    store().reset();
    api.getTableData.mockReset().mockResolvedValue(result([first, second]));
    api.updateRow.mockReset().mockResolvedValue(undefined);
    api.deleteRows.mockReset().mockResolvedValue(undefined);
    api.insertRow.mockReset().mockResolvedValue(undefined);
    await store().openTable("db", "users");
  });

  it.each(["update", "delete", "insert"])("keeps new work after a late %s", async (operation) => {
    const late = deferred();
    store().setEdit(0, "email", "original");
    store().toggleRowSelection(0);
    store().startAddRow();
    api.updateRow.mockReturnValueOnce(late.promise);
    api.insertRow.mockReturnValueOnce(late.promise);
    api.deleteRows.mockReturnValueOnce(late.promise);
    const save = operation === "update" ? store().commitEdits()
      : operation === "insert" ? store().commitNewRow() : store().deleteSelectedRows();

    await store().openTable("other", "users");
    store().setEdit(0, "email", "later");
    store().toggleRowSelection(1);
    store().startAddRow();
    store().setNewRowValue("email", "draft");
    late.resolve(result([]));
    await save;

    expect(Object.values(store().pendingEdits).map((edit) => edit.changes)).toEqual([{ email: "later" }]);
    expect(store().selectedRows).toEqual(new Set([1]));
    expect(store().newRowValues).toEqual({ email: "draft" });
    expect(api.getTableData).toHaveBeenCalledTimes(2);
  });

  it("deletes only the row in the single-row confirmation", async () => {
    store().toggleRowSelection(0);
    await store().deleteSelectedRows(new Set([1]));
    expect(api.deleteRows).toHaveBeenCalledWith("db", "users", [{ id: 2 }]);
  });

  it("reports an interrupted batch before writing through a changed connection", async () => {
    const late = deferred();
    store().setEdit(0, "email", "saved");
    store().setEdit(1, "email", "unsaved");
    api.updateRow.mockReturnValueOnce(late.promise);
    const save = store().commitEdits();
    store().reset();
    await store().openTable("other", "users");
    late.resolve(result([]));
    await expect(save).rejects.toThrow("Table changed");
    expect(api.updateRow).toHaveBeenCalledTimes(1);
  });

  it("retries only the failed part of a save", async () => {
    store().setEdit(0, "email", "saved");
    store().setEdit(1, "email", "retry");
    api.updateRow.mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("busy"));
    await expect(store().commitEdits()).rejects.toThrow("busy");
    await store().commitEdits();
    expect(api.updateRow.mock.calls.map((call) => call[2])).toEqual([{ id: 1 }, { id: 2 }, { id: 2 }]);
  });

  it("keeps an edit made while saving the previous value", async () => {
    const late = deferred();
    store().setEdit(0, "email", "first");
    api.updateRow.mockReturnValueOnce(late.promise);
    const save = store().commitEdits();
    store().setEdit(0, "email", "second");
    late.resolve(result([]));
    await save;
    await store().commitEdits();
    expect(api.updateRow.mock.calls.map((call) => call[3])).toEqual([{ email: "first" }, { email: "second" }]);
  });

  it("clears a failed page error when a retry succeeds", async () => {
    api.getTableData.mockRejectedValueOnce(new Error("offline"));
    await store().refresh();
    expect(store().error).toBe("offline");
    await store().refresh();
    expect(store().error).toBeNull();
  });
});
