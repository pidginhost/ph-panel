// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DialogManager } from "./DialogManager";
import { useUiStore } from "../../stores/ui.store";
import { useFileStore } from "../../stores/file.store";
import { useSelectionStore } from "../../stores/selection.store";
import { useFileOperations } from "../../hooks/useFileOperations";

const api = vi.hoisted(() => ({ rename: vi.fn(), createFile: vi.fn(), move: vi.fn(), copy: vi.fn() }));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));
vi.mock("../../lib/client", () => ({ getFileAPI: () => api }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string, values?: { error?: unknown }) => values?.error ? `${key}: ${values.error}` : key }),
}));
vi.mock("sonner", () => ({ toast }));
vi.mock("../viewers/FileViewer", () => ({ FileViewer: () => null }));

const taken = new Error("name is taken");
const refresh = vi.fn();
let root: Root;
let host: HTMLDivElement;
let operations: ReturnType<typeof useFileOperations>;

function Page() {
  operations = useFileOperations();
  return <DialogManager />;
}

beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  for (const mock of [...Object.values(api), toast.success, toast.error, refresh]) mock.mockReset().mockResolvedValue(undefined);
  useFileStore.setState({ currentPath: "/docs", refreshCurrentDirectory: refresh });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root.render(<Page />));
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  useUiStore.getState().closeDialog();
  useSelectionStore.getState().clearClipboard();
  vi.unstubAllGlobals();
});

async function submit(name: string) {
  const input = document.querySelector("input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, name);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => document.querySelector("form")!.requestSubmit());
}

it.each([
  ["rename", { path: "/docs/a.txt", name: "a.txt" }, api.rename],
  ["createFile", {}, api.createFile],
] as const)("keeps the %s dialog and the typed name when the name is taken", async (dialog, props, call) => {
  await act(async () => useUiStore.getState().openDialog(dialog, props));
  call.mockRejectedValueOnce(taken);
  await submit("b.txt");
  expect(document.querySelector("input")?.value).toBe("b.txt");

  await submit("c.txt");
  expect(document.querySelector("input")).toBeNull();
  expect(call).toHaveBeenCalledTimes(2);
});

it.each(["cut", "copy"] as const)("names the item that stopped a %s and shows what was done before it", async (action) => {
  const call = action === "cut" ? api.move : api.copy;
  call.mockResolvedValueOnce(undefined).mockRejectedValueOnce(taken);
  await act(async () => useSelectionStore.setState({ clipboard: { action, paths: ["/a.txt", "/b.txt"] } }));
  await act(async () => operations.pasteFromClipboard());

  expect(toast.error).toHaveBeenCalledWith(expect.stringContaining("b.txt: name is taken"));
  expect(refresh).toHaveBeenCalled();
});
