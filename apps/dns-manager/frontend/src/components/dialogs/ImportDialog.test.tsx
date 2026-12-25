// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import i18n from "../../i18n";
import en from "../../i18n/en.json";
import { getDNSAPI } from "../../lib/client";
import { createDesktopDNSAPI } from "../../lib/desktop-api";
import { callService } from "../../lib/runtime";
import { createWebDNSAPI } from "../../lib/web-api";
import { useDNSStore } from "../../stores/dns.store";
import { useUiStore } from "../../stores/ui.store";
import { DialogManager } from "./DialogManager";

vi.mock("../../lib/client", () => ({ getDNSAPI: vi.fn() }));
vi.mock("../../lib/runtime", () => ({ callService: vi.fn() }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const fetchRecords = vi.fn();
let root: Root;

beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  await i18n.changeLanguage("en");
  useDNSStore.setState({
    selectedZone: { id: "zone", name: "example.com", status: "active", nameservers: [], record_count: 1 },
    fetchRecords,
  });
  useUiStore.getState().openDialog("import-zone");
  root = createRoot(document.createElement("div"));
  await act(async () => root.render(<DialogManager />));
});

afterEach(async () => {
  await act(async () => root.unmount());
  vi.unstubAllGlobals();
  vi.resetAllMocks();
});

async function submit(text: string) {
  const input = document.querySelector("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  const button = Array.from(document.querySelectorAll("button")).find((b) => b.textContent === en.import)!;
  await act(async () => button.click());
}

it.each([
  { mode: "web", status: 422, error: "no_importable_records" },
  { mode: "web", status: 500, error: "panel error: no_importable_records" },
  { mode: "desktop", error: "no_importable_records" },
  { mode: "desktop", error: "panel error: no_importable_records" },
])("keeps a refused $mode paste open for $error", async ({ mode, status, error }) => {
  if (mode === "desktop") {
    vi.mocked(getDNSAPI).mockReturnValue(createDesktopDNSAPI());
    vi.mocked(callService).mockRejectedValue(error);
  } else {
    vi.mocked(getDNSAPI).mockReturnValue(createWebDNSAPI());
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({ error }, { status })));
  }
  await submit("www IN A");
  expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe(en.importNothingUsable);
  expect(document.querySelector("textarea")?.value).toBe("www IN A");
  expect(toast.success).not.toHaveBeenCalled();
  expect(fetchRecords).not.toHaveBeenCalled();
});

it.each([
  { mode: "web", records: null },
  { mode: "web", records: [] },
  { mode: "desktop", records: null },
  { mode: "desktop", records: [] },
])("warns and refreshes on a zero import ($mode, $records)", async ({ mode, records }) => {
  if (mode === "desktop") {
    vi.mocked(getDNSAPI).mockReturnValue(createDesktopDNSAPI());
    vi.mocked(callService).mockResolvedValue(records);
  } else {
    vi.mocked(getDNSAPI).mockReturnValue(createWebDNSAPI());
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({ imported: 0, records })));
  }
  await submit("; comment");
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("Check your DNS records");
  expect(document.querySelector("textarea")?.value).toBe("; comment");
  expect(toast.success).not.toHaveBeenCalled();
  expect(fetchRecords).toHaveBeenCalledWith("zone");
});

it("closes and refreshes after a successful retry", async () => {
  vi.mocked(getDNSAPI).mockReturnValue(createDesktopDNSAPI());
  vi.mocked(callService).mockRejectedValueOnce("panel error: zone_import_failed")
    .mockResolvedValueOnce([{ id: "one" }]);
  await submit("www IN A 192.0.2.1");
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("zone_import_failed");
  await submit("www IN A 192.0.2.2");
  expect(document.querySelector("textarea")).toBeNull();
  expect(toast.success).toHaveBeenCalledTimes(1);
  expect(fetchRecords).toHaveBeenCalledWith("zone");
});
