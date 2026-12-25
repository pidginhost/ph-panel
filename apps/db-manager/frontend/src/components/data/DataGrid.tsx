import { useRef, useState, useCallback } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { ArrowUp, ArrowDown, Pencil, Trash2, Copy } from "lucide-react";
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@phpanel/ui/components/context-menu";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { toast } from "sonner";
import { rowKey, useTableStore } from "../../stores/table.store";
import { cn } from "@phpanel/ui/lib/utils";

export function DataGrid() {
  const {
    columns,
    rows,
    totalRows,
    primaryKeyColumns,
    currentOffset,
    pageSize,
    sortBy,
    sortDir,
    isLoading,
    error,
    pendingEdits,
    selectedRows,
    isAddingRow,
    newRowValues,
    applySort,
    fetchPage,
    setEdit,
    setNewRowValue,
    toggleRowSelection,
    deleteSelectedRows,
  } = useTableStore();

  const parentRef = useRef<HTMLDivElement>(null);
  const [editCell, setEditCell] = useState<{ row: number; col: string } | null>(null);
  const [deleteRowIndex, setDeleteRowIndex] = useState<number | null>(null);

  // Both hold an index into rows, which means another row once rows change.
  const [indexedRows, setIndexedRows] = useState(rows);
  if (indexedRows !== rows) {
    setIndexedRows(rows);
    setEditCell(null);
    setDeleteRowIndex(null);
  }

  const rowVirtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => parentRef.current,
    estimateSize: () => 32,
    overscan: 10,
  });

  const canEdit = primaryKeyColumns.length > 0;

  const handleCellDoubleClick = (rowIndex: number, colName: string) => {
    if (!canEdit) return;
    setEditCell({ row: rowIndex, col: colName });
  };

  const handleCellBlur = useCallback(
    (rowIndex: number, colName: string, value: string) => {
      const original = rows[rowIndex]?.[colName];
      if (String(original ?? "") !== value) {
        setEdit(rowIndex, colName, value === "" ? null : value);
      }
      setEditCell(null);
    },
    [rows, setEdit],
  );

  const handleCellKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLInputElement>, rowIndex: number, colName: string) => {
      if (e.key === "Escape") {
        setEditCell(null);
        return;
      }
      if (e.key === "Enter" || e.key === "Tab") {
        e.preventDefault();
        e.currentTarget.blur();
        // Move to next cell
        const colIdx = columns.findIndex((c) => c.name === colName);
        if (e.key === "Tab" && !e.shiftKey) {
          // Next column, or next row first column
          if (colIdx < columns.length - 1) {
            setEditCell({ row: rowIndex, col: columns[colIdx + 1].name });
          } else if (rowIndex < rows.length - 1) {
            setEditCell({ row: rowIndex + 1, col: columns[0].name });
          }
        } else if (e.key === "Tab" && e.shiftKey) {
          // Previous column
          if (colIdx > 0) {
            setEditCell({ row: rowIndex, col: columns[colIdx - 1].name });
          } else if (rowIndex > 0) {
            setEditCell({ row: rowIndex - 1, col: columns[columns.length - 1].name });
          }
        } else if (e.key === "Enter") {
          // Next row, same column
          if (rowIndex < rows.length - 1) {
            setEditCell({ row: rowIndex + 1, col: colName });
          }
        }
      }
    },
    [columns, rows],
  );

  if (error) {
    return (
      <div className="flex-1 flex items-center justify-center text-destructive text-sm p-4">
        {error}
      </div>
    );
  }

  if (columns.length === 0 && !isLoading) {
    return (
      <div className="flex-1 flex items-center justify-center text-muted-foreground text-sm">
        Select a table to view data
      </div>
    );
  }

  return (
    <div className="flex-1 flex flex-col overflow-hidden">
      {/* Header */}
      <div className="flex bg-muted/50 border-b text-xs font-medium shrink-0 overflow-x-auto">
        <div className="w-10 shrink-0 px-2 py-1.5 border-r flex items-center">
          #
        </div>
        {columns.map((col) => (
          <button
            key={col.name}
            className="min-w-[120px] max-w-[300px] flex-1 px-2 py-1.5 border-r text-left hover:bg-accent/50 flex items-center gap-1"
            onClick={() => applySort(col.name)}
          >
            <span className="truncate">{col.name}</span>
            {sortBy === col.name &&
              (sortDir === "asc" ? (
                <ArrowUp className="w-3 h-3 shrink-0" />
              ) : (
                <ArrowDown className="w-3 h-3 shrink-0" />
              ))}
            <span className="ml-auto text-[10px] text-muted-foreground shrink-0">
              {col.data_type}
            </span>
          </button>
        ))}
      </div>

      {/* Inline new row */}
      {isAddingRow && (
        <div className="flex items-center text-xs border-b bg-green-50 dark:bg-green-950/30 shrink-0">
          <div className="w-10 shrink-0 px-2 py-1 border-r text-green-600 font-medium">
            +
          </div>
          {columns.map((col) => (
            <div
              key={col.name}
              className="min-w-[120px] max-w-[300px] flex-1 px-2 py-1 border-r"
            >
              <input
                className="w-full bg-transparent outline-none placeholder:text-muted-foreground/50"
                value={newRowValues[col.name] ?? ""}
                onChange={(e) => setNewRowValue(col.name, e.target.value)}
                placeholder={col.data_type}
              />
            </div>
          ))}
        </div>
      )}

      {/* Virtual rows */}
      <div ref={parentRef} className="flex-1 overflow-auto">
        <div
          style={{
            height: `${rowVirtualizer.getTotalSize()}px`,
            width: "100%",
            position: "relative",
          }}
        >
          {rowVirtualizer.getVirtualItems().map((virtualRow) => {
            const row = rows[virtualRow.index];
            const isSelected = selectedRows.has(virtualRow.index);
            const rowEdits = row && pendingEdits[rowKey(row, primaryKeyColumns)]?.changes;

            return (
              <ContextMenu key={virtualRow.index}>
                <ContextMenuTrigger asChild>
                  <div
                    className={cn(
                      "flex items-center text-xs border-b absolute w-full",
                      isSelected && "bg-accent",
                      !isSelected && "hover:bg-muted/30",
                    )}
                    style={{
                      height: `${virtualRow.size}px`,
                      transform: `translateY(${virtualRow.start}px)`,
                    }}
                  >
                    {/* Row number / checkbox */}
                    <div
                      className="w-10 shrink-0 px-2 py-1 border-r text-muted-foreground cursor-pointer"
                      onClick={() => toggleRowSelection(virtualRow.index)}
                    >
                      {currentOffset + virtualRow.index + 1}
                    </div>

                {columns.map((col) => {
                  const value = rowEdits?.[col.name] !== undefined
                    ? rowEdits[col.name]
                    : row?.[col.name];
                  const isEditing =
                    editCell?.row === virtualRow.index && editCell?.col === col.name;
                  const isModified = rowEdits?.[col.name] !== undefined;

                  return (
                    <div
                      key={col.name}
                      className={cn(
                        "min-w-[120px] max-w-[300px] flex-1 px-2 py-1 border-r truncate",
                        isModified && "bg-yellow-100 dark:bg-yellow-900/30",
                        canEdit && !isEditing && "cursor-text",
                      )}
                      onDoubleClick={() => handleCellDoubleClick(virtualRow.index, col.name)}
                    >
                      {isEditing ? (
                        <input
                          className="w-full bg-transparent outline-none ring-1 ring-primary rounded px-1 -mx-1"
                          defaultValue={String(value ?? "")}
                          autoFocus
                          onBlur={(e) =>
                            handleCellBlur(virtualRow.index, col.name, e.target.value)
                          }
                          onKeyDown={(e) =>
                            handleCellKeyDown(e, virtualRow.index, col.name)
                          }
                        />
                      ) : value === null || value === undefined ? (
                        <span className="italic text-muted-foreground">NULL</span>
                      ) : (
                        String(value)
                      )}
                    </div>
                  );
                })}
                  </div>
                </ContextMenuTrigger>
                <ContextMenuContent className="w-48 rounded-xl">
                  <ContextMenuItem
                    disabled={!canEdit}
                    onClick={() => {
                      if (columns.length > 0) {
                        setEditCell({ row: virtualRow.index, col: columns[0].name });
                      }
                    }}
                  >
                    <Pencil className="mr-2 h-4 w-4" />
                    Edit Row
                  </ContextMenuItem>
                  <ContextMenuItem
                    onClick={() => {
                      const vals = columns.map((c) => String(row?.[c.name] ?? "")).join("\t");
                      navigator.clipboard.writeText(vals);
                      toast.success("Row copied");
                    }}
                  >
                    <Copy className="mr-2 h-4 w-4" />
                    Copy Row
                  </ContextMenuItem>
                  <ContextMenuSeparator />
                  <ContextMenuItem
                    disabled={!canEdit}
                    className="text-destructive focus:text-destructive"
                    onClick={() => {
                      // Select the row so it's visually highlighted
                      if (!selectedRows.has(virtualRow.index)) {
                        toggleRowSelection(virtualRow.index);
                      }
                      setDeleteRowIndex(virtualRow.index);
                    }}
                  >
                    <Trash2 className="mr-2 h-4 w-4" />
                    Delete Row
                  </ContextMenuItem>
                </ContextMenuContent>
              </ContextMenu>
            );
          })}
        </div>
      </div>

      {/* Pagination */}
      {totalRows > pageSize && (
        <div className="flex items-center justify-between px-3 py-1 border-t bg-muted/50 text-xs shrink-0">
          <span>
            Showing {currentOffset + 1}-{Math.min(currentOffset + rows.length, totalRows)} of{" "}
            {totalRows.toLocaleString()}
          </span>
          <div className="flex gap-1">
            <button
              className="px-2 py-0.5 rounded hover:bg-accent disabled:opacity-50"
              disabled={currentOffset === 0}
              onClick={() => fetchPage(Math.max(0, currentOffset - pageSize))}
            >
              Prev
            </button>
            <button
              className="px-2 py-0.5 rounded hover:bg-accent disabled:opacity-50"
              disabled={currentOffset + pageSize >= totalRows}
              onClick={() => fetchPage(currentOffset + pageSize)}
            >
              Next
            </button>
          </div>
        </div>
      )}

      {isLoading && (
        <div className="absolute inset-0 bg-background/50 flex items-center justify-center">
          <span className="text-sm text-muted-foreground">Loading...</span>
        </div>
      )}

      <AlertDialog
        open={deleteRowIndex !== null}
        onOpenChange={(open) => {
          if (!open) {
            if (deleteRowIndex !== null && selectedRows.has(deleteRowIndex)) {
              toggleRowSelection(deleteRowIndex);
            }
            setDeleteRowIndex(null);
          }
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete row?</AlertDialogTitle>
            <AlertDialogDescription asChild>
              <div>
                <p>This action cannot be undone.</p>
                {deleteRowIndex !== null && rows[deleteRowIndex] && (
                  <div className="mt-2 p-2 rounded bg-muted text-xs font-mono space-y-0.5 max-h-32 overflow-auto">
                    {(primaryKeyColumns.length > 0 ? primaryKeyColumns : columns.slice(0, 3).map(c => c.name)).map((col) => (
                      <div key={col}>
                        <span className="text-muted-foreground">{col}:</span>{" "}
                        {String(rows[deleteRowIndex][col] ?? "NULL")}
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
              onClick={async () => {
                if (deleteRowIndex === null) return;
                try {
                  if (!selectedRows.has(deleteRowIndex)) {
                    toggleRowSelection(deleteRowIndex);
                  }
                  await deleteSelectedRows();
                  toast.success("Row deleted");
                } catch (err) {
                  toast.error(`Failed to delete: ${err}`);
                }
                setDeleteRowIndex(null);
              }}
            >
              Delete
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
