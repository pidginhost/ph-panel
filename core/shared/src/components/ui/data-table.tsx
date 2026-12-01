import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  type ColumnDef,
  type SortingState,
  type ColumnFiltersState,
  type RowData,
  columnFilteringFeature,
  createFilteredRowModel,
  createPaginatedRowModel,
  createSortedRowModel,
  filterFns,
  flexRender,
  rowPaginationFeature,
  rowSortingFeature,
  sortFns,
  tableFeatures,
  useTable,
} from "@tanstack/react-table";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@phpanel/ui/components/table";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { ChevronLeft, ChevronRight, Search } from "lucide-react";

// The full built-in fn registries keep "auto" sort and filter resolution
// the same as v8, which bundled every built-in.
const dataTableFeatures = tableFeatures({
  columnFilteringFeature,
  rowSortingFeature,
  rowPaginationFeature,
  filteredRowModel: createFilteredRowModel(),
  sortedRowModel: createSortedRowModel(),
  paginatedRowModel: createPaginatedRowModel(),
  filterFns,
  sortFns,
});

export type DataTableFeatures = typeof dataTableFeatures;

interface FacetFilter {
  columnKey: string;
  label: string;
  allLabel?: string;
  /** Turns a raw column value into the option text. */
  formatValue?: (value: string) => string;
}

const pageSizes = [10, 25, 50, 100];

interface DataTableProps<TData extends RowData> {
  columns: ColumnDef<DataTableFeatures, TData>[];
  data: TData[];
  searchKey?: string;
  searchPlaceholder?: string;
  pageSize?: number;
  facetFilters?: FacetFilter[];
  /** For rows replaced by a poll: stay on the current page instead of returning to the first. */
  keepPage?: boolean;
}

export function DataTable<TData extends RowData>({
  columns,
  data,
  searchKey,
  searchPlaceholder,
  pageSize,
  facetFilters,
  keepPage,
}: DataTableProps<TData>) {
  const { t } = useTranslation();
  const searchLabel = searchPlaceholder ?? t("dataTable.search");
  const [sorting, setSorting] = useState<SortingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);

  // A facet picks one exact value; the default string filter matches substrings.
  const facetKeys = facetFilters?.map((f) => f.columnKey).join("\n") ?? "";
  const tableColumns = useMemo(() => {
    const keys = new Set(facetKeys.split("\n"));
    return columns.map((column): ColumnDef<DataTableFeatures, TData> =>
      "accessorKey" in column && typeof column.accessorKey === "string" && keys.has(column.accessorKey) && !column.filterFn
        ? { ...column, filterFn: (row, columnId, value) => String(row.getValue(columnId)) === value }
        : column,
    );
  }, [columns, facetKeys]);

  const table = useTable({
    features: dataTableFeatures,
    data,
    columns: tableColumns,
    // keepPage turns off the table's own reset, which also fires on new rows.
    // A new sort or filter still starts from the first page.
    onSortingChange: (updater) => {
      setSorting(updater);
      if (keepPage) table.setPageIndex(0);
    },
    onColumnFiltersChange: (updater) => {
      setColumnFilters(updater);
      if (keepPage) table.setPageIndex(0);
    },
    state: { sorting, columnFilters },
    initialState: { pagination: { pageIndex: 0, pageSize: pageSize ?? pageSizes[0] } },
    autoResetPageIndex: !keepPage,
  });

  const pageIndex = table.state.pagination.pageIndex;
  const pageCount = table.getPageCount();
  useEffect(() => {
    // Rows went away under a kept page: show the last page that still exists.
    if (keepPage && pageIndex > 0 && pageIndex >= pageCount) table.setPageIndex(Math.max(0, pageCount - 1));
  }, [keepPage, pageIndex, pageCount, table]);

  // A caller that sets pageSize pages on the server and shows its own totals.
  const ownsPaging = pageSize === undefined;
  const multiPage = pageCount > 1;

  return (
    <div className="space-y-3">
      {(searchKey || facetFilters) && (
        <div className="flex flex-wrap items-center gap-2">
          {searchKey && (
            <div className="relative w-full max-w-sm">
              <Search className="absolute left-2.5 top-2.5 h-4 w-4 text-muted-foreground" />
              <Input
                placeholder={searchLabel}
                aria-label={searchLabel}
                value={(table.getColumn(searchKey)?.getFilterValue() as string) ?? ""}
                onChange={(e) =>
                  table.getColumn(searchKey)?.setFilterValue(e.target.value)
                }
                className="pl-8 h-9"
              />
            </div>
          )}
          {facetFilters?.map((filter) => {
            const column = table.getColumn(filter.columnKey);
            if (!column) return null;
            // Options are text, as the filter compares text: 0 is a value, an empty cell is not.
            const uniqueValues = Array.from(
              new Set(
                data
                  .map((row) => (row as Record<string, unknown>)[filter.columnKey])
                  .filter((v) => v !== null && v !== undefined && v !== "")
                  .map(String),
              ),
            ).sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
            if (uniqueValues.length <= 1) return null;
            return (
              <Select
                key={filter.columnKey}
                value={(column.getFilterValue() as string) ?? "__all__"}
                onValueChange={(v) => column.setFilterValue(v === "__all__" ? undefined : v)}
              >
                <SelectTrigger className="w-auto min-w-[140px] h-9" aria-label={filter.label}>
                  <SelectValue placeholder={filter.label} />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="__all__">{filter.allLabel ?? t("dataTable.allOf", { label: filter.label })}</SelectItem>
                  {uniqueValues.map((v) => (
                    <SelectItem key={v} value={v}>{filter.formatValue?.(v) ?? v}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            );
          })}
        </div>
      )}

      <div className="rounded-md border">
        <Table>
          <TableHeader>
            {table.getHeaderGroups().map((headerGroup) => (
              <TableRow key={headerGroup.id}>
                {headerGroup.headers.map((header) => (
                  <TableHead key={header.id}>
                    {header.isPlaceholder
                      ? null
                      : flexRender(
                          header.column.columnDef.header,
                          header.getContext(),
                        )}
                  </TableHead>
                ))}
              </TableRow>
            ))}
          </TableHeader>
          <TableBody>
            {table.getRowModel().rows.length ? (
              table.getRowModel().rows.map((row) => (
                <TableRow key={row.id}>
                  {row.getAllCells().map((cell) => (
                    <TableCell key={cell.id}>
                      {flexRender(
                        cell.column.columnDef.cell,
                        cell.getContext(),
                      )}
                    </TableCell>
                  ))}
                </TableRow>
              ))
            ) : (
              <TableRow>
                <TableCell
                  colSpan={columns.length}
                  className="h-24 text-center text-muted-foreground"
                >
                  {t("dataTable.noResults")}
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </div>

      {(ownsPaging || multiPage) && (
        <div className="flex items-center justify-between text-sm text-muted-foreground">
          <div className="flex items-center gap-3">
            {multiPage && (
              <span>{t("dataTable.pageOf", { page: pageIndex + 1, pages: pageCount })}</span>
            )}
            {ownsPaging && (
              <span>{t("dataTable.rows", { count: table.getFilteredRowModel().rows.length })}</span>
            )}
          </div>
          <div className="flex items-center gap-1">
            {ownsPaging && data.length > pageSizes[0] && (
              <Select
                value={String(table.state.pagination.pageSize)}
                onValueChange={(v) => table.setPageSize(Number(v))}
              >
                <SelectTrigger className="w-auto h-8" aria-label={t("dataTable.rowsPerPage")}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {pageSizes.map((size) => (
                    <SelectItem key={size} value={String(size)}>{t("dataTable.perPage", { size })}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
            {multiPage && (
              <>
                <Button
                  variant="outline"
                  size="icon-sm"
                  aria-label={t("dataTable.previousPage")}
                  onClick={() => table.previousPage()}
                  disabled={!table.getCanPreviousPage()}
                >
                  <ChevronLeft className="h-4 w-4" />
                </Button>
                <Button
                  variant="outline"
                  size="icon-sm"
                  aria-label={t("dataTable.nextPage")}
                  onClick={() => table.nextPage()}
                  disabled={!table.getCanNextPage()}
                >
                  <ChevronRight className="h-4 w-4" />
                </Button>
              </>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
