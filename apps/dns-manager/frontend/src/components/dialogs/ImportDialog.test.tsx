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

const adds = { replaces: false, counted: false, import: 0, replace: 0, skipped: null };

// Answers the preview, then hands the import to the test's own answer.
function mockBackend(mode: string, preview: unknown, answer: () => unknown) {
  if (mode === "desktop") {
    vi.mocked(getDNSAPI).mockReturnValue(createDesktopDNSAPI());
    vi.mocked(callService).mockImplementation(async (method) =>
      method === "DNSService.PreviewImport" ? preview : answer(),
    );
  } else {
    vi.mocked(getDNSAPI).mockReturnValue(createWebDNSAPI());
    vi.stubGlobal("fetch", vi.fn(async (url: string) =>
      url.endsWith("/import/preview") ? Response.json(preview) : answer(),
    ));
  }
}

async function click(label: string) {
  const button = Array.from(document.querySelectorAll("button")).find((b) => b.textContent === label)!;
  await act(async () => button.click());
}

async function submit(text: string) {
  const input = document.querySelector("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await click(en.import);
}

it.each([
  { mode: "web", status: 422, error: "no_importable_records" },
  { mode: "web", status: 500, error: "panel error: no_importable_records" },
  { mode: "desktop", error: "no_importable_records" },
  { mode: "desktop", error: "panel error: no_importable_records" },
])("keeps a refused $mode paste open for $error", async ({ mode, status, error }) => {
  mockBackend(mode, adds, () => {
    if (mode === "desktop") throw error;
    return Response.json({ error }, { status });
  });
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
  mockBackend(mode, adds, () => (mode === "desktop" ? records : Response.json({ imported: 0, records })));
  await submit("; comment");
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("Check your DNS records");
  expect(document.querySelector("textarea")?.value).toBe("; comment");
  expect(toast.success).not.toHaveBeenCalled();
  expect(fetchRecords).toHaveBeenCalledWith("zone");
});

it("closes and refreshes after a successful retry", async () => {
  const answer = vi.fn().mockRejectedValueOnce("panel error: zone_import_failed").mockResolvedValueOnce([{ id: "one" }]);
  mockBackend("desktop", adds, answer);
  await submit("www IN A 192.0.2.1");
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("zone_import_failed");
  await submit("www IN A 192.0.2.2");
  expect(document.querySelector("textarea")).toBeNull();
  expect(toast.success).toHaveBeenCalledTimes(1);
  expect(fetchRecords).toHaveBeenCalledWith("zone");
});

const skipped = [{ type: "A", name: "bad", content: "x", reason: "invalid A record" }];

it.each(["web", "desktop"])("asks before it replaces the zone and lists what is left out (%s)", async (mode) => {
  const answer = vi.fn(() => (mode === "desktop" ? [{ id: "one" }] : Response.json({ records: [{ id: "one" }] })));
  mockBackend(mode, { replaces: true, counted: true, import: 2, replace: 7, skipped }, answer);
  await submit("www IN A 192.0.2.1");
  const dialog = document.querySelector('[role="dialog"]')!;
  expect(dialog.textContent).toContain("example.com");
  expect(dialog.textContent).toContain("Records to import: 2");
  expect(dialog.textContent).toContain("Current records to delete: 7");
  expect(dialog.textContent).toMatch(/bad.*invalid A record/);
  expect(answer).not.toHaveBeenCalled();

  await click(en.back);
  expect(document.querySelector("textarea")?.value).toBe("www IN A 192.0.2.1");
  expect(answer).not.toHaveBeenCalled();

  await click(en.import);
  await click(en.importReplace);
  expect(answer).toHaveBeenCalledTimes(1);
  expect(document.querySelector("textarea")).toBeNull();
  expect(toast.success).toHaveBeenCalledTimes(1);
});

it("asks without numbers when the panel cannot preview", async () => {
  const answer = vi.fn(() => [{ id: "one" }]);
  mockBackend("desktop", { ...adds, replaces: true }, answer);
  await submit("www IN A 192.0.2.1");
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain(en.importUnknown);
  expect(answer).not.toHaveBeenCalled();
  await click(en.importReplace);
  expect(answer).toHaveBeenCalledTimes(1);
});

it("lists the reasons when nothing can be imported", async () => {
  const answer = vi.fn();
  mockBackend("desktop", { replaces: true, counted: true, import: 0, replace: 7, skipped }, answer);
  await submit("bad IN A x");
  expect(document.querySelector('[role="alert"]')?.textContent).toBe(en.importNothingUsable);
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain("invalid A record");
  expect(document.querySelector("textarea")?.value).toBe("bad IN A x");
  expect(answer).not.toHaveBeenCalled();
});

it("imports into an empty zone without asking", async () => {
  const answer = vi.fn(() => [{ id: "one" }]);
  mockBackend("desktop", { replaces: true, counted: true, import: 1, replace: 0, skipped: [] }, answer);
  await submit("www IN A 192.0.2.1");
  expect(answer).toHaveBeenCalledTimes(1);
});

it.each(["web", "desktop"])("protects the empty zone seen in the preview (%s)", async (mode) => {
  const bind = "www IN A 192.0.2.1";
  mockBackend(mode, { replaces: true, counted: true, import: 1, replace: 0, skipped: [] }, () => {
    if (mode === "desktop") throw new Error("panel error: dns_import_changed");
    return Response.json({ error: "dns_import_changed" }, { status: 409 });
  });
  await submit(bind);
  if (mode === "desktop") {
    expect(callService).toHaveBeenLastCalledWith("DNSService.ImportZone", "zone", bind, 0);
  } else {
    expect(fetch).toHaveBeenLastCalledWith(expect.stringMatching(/\/import$/), expect.objectContaining({
      body: JSON.stringify({ bind_data: bind, expected_replace: 0 }),
    }));
  }
  expect(document.querySelector('[role="alert"]')?.textContent).toMatch(/changed/i);
  expect(document.querySelector("textarea")?.value).toBe(bind);
  expect(toast.success).not.toHaveBeenCalled();
});

it("does not treat a double click on Import as confirmation", async () => {
  const answer = vi.fn(() => [{ id: "one" }]);
  mockBackend("desktop", { ...adds, replaces: true }, answer);
  await submit("www IN A 192.0.2.1");
  const button = Array.from(document.querySelectorAll("button")).find((b) => b.textContent === en.importReplace)!;
  await act(async () => {
    button.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 2 }));
  });
  expect(answer).not.toHaveBeenCalled();
  await click(en.importReplace);
  expect(answer).toHaveBeenCalledTimes(1);
});
