// core/shared has no test runner, so the admin suite covers the shared
// DataTable: header sorting, search and facet filters, and pagination.

import { afterEach, beforeAll, describe, expect, it } from "vitest";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ColumnDef } from "@tanstack/react-table";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import i18n from "@phpanel/core-shared/i18n";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

interface Site {
  name: string;
  status: string;
}

const sites: Site[] = Array.from({ length: 12 }, (_, i) => ({
  name: `site-${String(i + 1).padStart(2, "0")}`,
  status: i < 3 ? "suspended" : "active",
}));

const columns: ColumnDef<DataTableFeatures, Site>[] = [
  { accessorKey: "name", header: ({ column }) => <ColumnHeader column={column} title="Name" /> },
  { accessorKey: "status", header: "Status" },
];

afterEach(async () => {
  await i18n.changeLanguage("en");
});

function shownNames() {
  const body = screen.getAllByRole("rowgroup")[1];
  return within(body).getAllByRole("row").map((row) => within(row).getAllByRole("cell")[0].textContent);
}

describe("DataTable", () => {
  it("pages, sorts from the header and filters by search", async () => {
    const user = userEvent.setup();
    render(<DataTable columns={columns} data={sites} searchKey="name" />);

    expect(screen.getByText("Page 1 of 2")).toBeInTheDocument();
    expect(shownNames()).toHaveLength(10);

    const sortByName = screen.getByRole("button", { name: "Name" });
    await user.click(sortByName);
    expect(shownNames()[0]).toBe("site-01");
    await user.click(sortByName);
    expect(shownNames()[0]).toBe("site-12");

    const [previous, next] = screen.getAllByRole("button").slice(-2);
    expect(previous).toBeDisabled();
    await user.click(next);
    expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
    expect(shownNames()).toEqual(["site-02", "site-01"]);
    expect(next).toBeDisabled();

    // A new filter returns to the first page; string search ignores case.
    await user.type(screen.getByPlaceholderText("Search..."), "SITE-1");
    expect(shownNames()).toEqual(["site-12", "site-11", "site-10"]);
    expect(screen.queryByText(/^Page /)).not.toBeInTheDocument();
  });

  it("filters by a facet and clears it with the all option", async () => {
    const user = userEvent.setup();
    render(<DataTable columns={columns} data={sites} facetFilters={[{ columnKey: "status", label: "Status" }]} />);

    await user.click(screen.getByRole("combobox", { name: "Status" }));
    await user.click(await screen.findByRole("option", { name: "suspended" }));
    expect(shownNames()).toEqual(["site-01", "site-02", "site-03"]);

    await user.click(screen.getByRole("combobox", { name: "Status" }));
    await user.click(await screen.findByRole("option", { name: "All Status" }));
    expect(shownNames()).toHaveLength(10);
    expect(screen.getByText("Page 1 of 2")).toBeInTheDocument();
  });

  it("matches a facet value exactly, not as a substring", async () => {
    const user = userEvent.setup();
    const rows: Site[] = [
      { name: "a", status: "active" },
      { name: "b", status: "inactive" },
      { name: "c", status: "active" },
    ];
    render(<DataTable columns={columns} data={rows} facetFilters={[{ columnKey: "status", label: "Status" }]} />);

    await user.click(screen.getByRole("combobox", { name: "Status" }));
    await user.click(await screen.findByRole("option", { name: "active" }));
    expect(shownNames()).toEqual(["a", "c"]);
  });

  // The API also sends numbers, zero included, and leaves some values empty.
  it("filters by a facet whose values are numbers and skips empty ones", async () => {
    const user = userEvent.setup();
    interface Plan {
      name: string;
      tier: number | null;
    }
    const plans: Plan[] = [
      { name: "free", tier: 0 },
      { name: "basic", tier: 1 },
      { name: "pro", tier: 10 },
      { name: "plus", tier: 2 },
      { name: "draft", tier: null },
    ];
    const planColumns: ColumnDef<DataTableFeatures, Plan>[] = [
      { accessorKey: "name", header: "Name" },
      { accessorKey: "tier", header: "Tier" },
    ];
    render(
      <DataTable
        columns={planColumns}
        data={plans}
        facetFilters={[{ columnKey: "tier", label: "Tier", formatValue: (v) => `Tier ${v}` }]}
      />,
    );

    await user.click(screen.getByRole("combobox", { name: "Tier" }));
    const options = (await screen.findAllByRole("option")).map((option) => option.textContent);
    expect(options).toEqual(["All Tier", "Tier 0", "Tier 1", "Tier 2", "Tier 10"]);
    await user.click(screen.getByRole("option", { name: "Tier 1" }));
    expect(shownNames()).toEqual(["basic"]);

    await user.click(screen.getByRole("combobox", { name: "Tier" }));
    await user.click(await screen.findByRole("option", { name: "Tier 0" }));
    expect(shownNames()).toEqual(["free"]);

    await user.click(screen.getByRole("combobox", { name: "Tier" }));
    await user.click(await screen.findByRole("option", { name: "All Tier" }));
    expect(shownNames()).toEqual(["free", "basic", "pro", "plus", "draft"]);
  });

  it("shows facet options through formatValue", async () => {
    const user = userEvent.setup();
    render(
      <DataTable
        columns={columns}
        data={sites}
        facetFilters={[{ columnKey: "status", label: "Status", formatValue: (v) => `State: ${v}` }]}
      />,
    );

    await user.click(screen.getByRole("combobox", { name: "Status" }));
    await user.click(await screen.findByRole("option", { name: "State: suspended" }));
    expect(shownNames()).toEqual(["site-01", "site-02", "site-03"]);
  });

  it("counts the matching rows even when they fit on one page", async () => {
    const user = userEvent.setup();
    render(<DataTable columns={columns} data={sites} searchKey="name" searchPlaceholder="Search sites" />);

    expect(screen.getByText("12 rows")).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: "Search sites" }), "site-1");
    expect(screen.getByText("3 rows")).toBeInTheDocument();
    expect(screen.queryByText(/^Page /)).not.toBeInTheDocument();

    await user.clear(screen.getByRole("textbox", { name: "Search sites" }));
    await user.type(screen.getByRole("textbox", { name: "Search sites" }), "site-12");
    expect(screen.getByText("1 row")).toBeInTheDocument();
  });

  it("lets the user show more rows per page", async () => {
    const user = userEvent.setup();
    render(<DataTable columns={columns} data={sites} />);

    expect(screen.getByRole("button", { name: "Previous page" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Next page" })).toBeEnabled();

    await user.click(screen.getByRole("combobox", { name: "Rows per page" }));
    await user.click(await screen.findByRole("option", { name: "25 per page" }));
    expect(shownNames()).toHaveLength(12);
    expect(screen.queryByText(/^Page /)).not.toBeInTheDocument();
    expect(screen.getByText("12 rows")).toBeInTheDocument();
  });

  it("offers no page size when every row fits the smallest page", () => {
    render(<DataTable columns={columns} data={sites.slice(0, 4)} />);
    expect(screen.getByText("4 rows")).toBeInTheDocument();
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
  });

  it("leaves counting and page size to a caller that pages on the server", () => {
    render(<DataTable columns={columns} data={sites} pageSize={50} />);
    expect(shownNames()).toHaveLength(12);
    expect(screen.queryByText("12 rows")).not.toBeInTheDocument();
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
  });

  describe("keepPage, for lists refreshed by a poll", () => {
    const many: Site[] = Array.from({ length: 25 }, (_, i) => ({
      name: `site-${String(i + 1).padStart(2, "0")}`,
      status: "active",
    }));

    it("stays on the page when the poll replaces the rows", async () => {
      const user = userEvent.setup();
      const { rerender } = render(<DataTable columns={columns} data={many} keepPage />);
      await user.click(screen.getByRole("button", { name: "Next page" }));
      expect(screen.getByText("Page 2 of 3")).toBeInTheDocument();

      rerender(<DataTable columns={columns} data={[...many]} keepPage />);
      // The table's own reset lands after the render, so give it time to happen.
      await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
      expect(screen.getByText("Page 2 of 3")).toBeInTheDocument();
      expect(shownNames()[0]).toBe("site-11");
    });

    it("moves to the last page when the rows shrink below the current one", async () => {
      const user = userEvent.setup();
      const { rerender } = render(<DataTable columns={columns} data={many} keepPage />);
      await user.click(screen.getByRole("button", { name: "Next page" }));
      await user.click(screen.getByRole("button", { name: "Next page" }));
      expect(screen.getByText("Page 3 of 3")).toBeInTheDocument();

      rerender(<DataTable columns={columns} data={many.slice(0, 12)} keepPage />);
      expect(await screen.findByText("Page 2 of 2")).toBeInTheDocument();
      expect(shownNames()).toEqual(["site-11", "site-12"]);

      rerender(<DataTable columns={columns} data={[]} keepPage />);
      expect(await screen.findByText("No results")).toBeInTheDocument();
      rerender(<DataTable columns={columns} data={many.slice(0, 3)} keepPage />);
      expect(shownNames()).toEqual(["site-01", "site-02", "site-03"]);
    });

    it("still returns to the first page on a new search or sort", async () => {
      const user = userEvent.setup();
      render(<DataTable columns={columns} data={many} searchKey="name" keepPage />);
      await user.click(screen.getByRole("button", { name: "Next page" }));
      await user.type(screen.getByRole("textbox", { name: "Search..." }), "site-0");
      expect(shownNames()[0]).toBe("site-01");

      // A search that still fills the page the user was on starts over as well.
      await user.clear(screen.getByRole("textbox", { name: "Search..." }));
      await user.click(screen.getByRole("button", { name: "Next page" }));
      await user.click(screen.getByRole("button", { name: "Next page" }));
      await user.type(screen.getByRole("textbox", { name: "Search..." }), "site");
      expect(screen.getByText("Page 1 of 3")).toBeInTheDocument();

      await user.clear(screen.getByRole("textbox", { name: "Search..." }));
      await user.click(screen.getByRole("button", { name: "Next page" }));
      expect(screen.getByText("Page 2 of 3")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Name" }));
      expect(screen.getByText("Page 1 of 3")).toBeInTheDocument();
    });

    it("goes back to the first page on new rows when the caller did not ask to keep it", async () => {
      const user = userEvent.setup();
      const { rerender } = render(<DataTable columns={columns} data={many} />);
      await user.click(screen.getByRole("button", { name: "Next page" }));
      rerender(<DataTable columns={columns} data={[...many]} />);
      expect(await screen.findByText("Page 1 of 3")).toBeInTheDocument();
    });
  });

  it("speaks the panel language in its own texts", async () => {
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    const { unmount } = render(
      <DataTable columns={columns} data={sites} searchKey="name" facetFilters={[{ columnKey: "status", label: "Stare" }]} />,
    );

    expect(screen.getByText("Pagina 1 din 2")).toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: "Stare" }));
    expect(await screen.findByRole("option", { name: "Stare: oricare" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await user.type(screen.getByRole("textbox", { name: "Căutați..." }), "nothing-matches");
    expect(screen.getByText("Niciun rezultat")).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/No results|Page 1 of/);
    unmount();
  });
});
