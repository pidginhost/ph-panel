import {
  RefreshCw,
  Plus,
  Trash2,
  Save,
  Download,
  Play,
} from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { toast } from "sonner";
import { useUiStore } from "../../stores/ui.store";
import { useTableStore } from "../../stores/table.store";
import { useQueryStore } from "../../stores/query.store";
import { useConnectionStore } from "../../stores/connection.store";
import { useDatabaseStore } from "../../stores/database.store";

export function Toolbar() {
  const { activeView, openDialog } = useUiStore();
  const { activeTable, pendingEdits, selectedRows, isAddingRow, refresh, commitEdits, cancelEdits, deleteSelectedRows, startAddRow, cancelAddRow, commitNewRow } = useTableStore();
  const { addTab, executeQuery, activeTabId, updateTabDatabase } = useQueryStore();
  const { connected } = useConnectionStore();
  const selectedDatabase = useDatabaseStore((s) => s.selectedDatabase);

  const hasPendingEdits = Object.keys(pendingEdits).length > 0;
  const hasPendingChanges = hasPendingEdits || isAddingRow;
  const hasSelection = selectedRows.size > 0;

  // Only show toolbar when connected and there are contextual actions
  if (!connected) return null;

  const hasActions =
    (activeView === "data" && activeTable) ||
    activeView === "query";

  if (!hasActions) return null;

  return (
    <div className="h-9 flex items-center gap-1 px-2 border-b bg-muted/30 shrink-0">
      {/* Data view actions */}
      {activeView === "data" && activeTable && (
        <>
          <Button variant="ghost" size="sm" className="h-7 text-xs gap-1" onClick={() => refresh()}>
            <RefreshCw className="w-3.5 h-3.5" />
            Refresh
          </Button>
          <Button
            variant="ghost"
            size="sm"
            className="h-7 text-xs gap-1"
            onClick={() => startAddRow()}
            disabled={isAddingRow}
          >
            <Plus className="w-3.5 h-3.5" />
            Add Row
          </Button>
          {hasSelection && (
            <Button
              variant="ghost"
              size="sm"
              className="h-7 text-xs gap-1 text-destructive"
              onClick={async () => {
                try {
                  const count = selectedRows.size;
                  await deleteSelectedRows();
                  toast.success(`Deleted ${count} row${count > 1 ? "s" : ""}`);
                } catch (err) {
                  toast.error(`Failed to delete: ${err}`);
                }
              }}
            >
              <Trash2 className="w-3.5 h-3.5" />
              Delete ({selectedRows.size})
            </Button>
          )}
          {hasPendingChanges && (
            <>
              <Button
                variant="default"
                size="sm"
                className="h-7 text-xs gap-1"
                onClick={async () => {
                  try {
                    if (isAddingRow) {
                      await commitNewRow();
                      toast.success("Row inserted");
                    }
                    if (hasPendingEdits && useTableStore.getState().pendingEdits === pendingEdits) {
                      await commitEdits();
                      toast.success("Changes saved");
                    }
                  } catch (err) {
                    toast.error(`Failed: ${err}`);
                  }
                }}
              >
                <Save className="w-3.5 h-3.5" />
                Apply
              </Button>
              <Button
                variant="ghost"
                size="sm"
                className="h-7 text-xs"
                onClick={() => {
                  cancelEdits();
                  cancelAddRow();
                }}
              >
                Discard
              </Button>
            </>
          )}
          <div className="flex-1" />
          <Button
            variant="ghost"
            size="sm"
            className="h-7 text-xs gap-1"
            onClick={() => openDialog("export")}
          >
            <Download className="w-3.5 h-3.5" />
            Export
          </Button>
        </>
      )}

      {/* Query view actions */}
      {activeView === "query" && (
        <>
          <Button
            variant="default"
            size="sm"
            className="h-7 text-xs gap-1"
            disabled={!selectedDatabase}
            onClick={() => {
              if (selectedDatabase) {
                updateTabDatabase(activeTabId, selectedDatabase);
              }
              executeQuery(activeTabId);
            }}
          >
            <Play className="w-3.5 h-3.5" />
            Execute
          </Button>
          <Button variant="ghost" size="sm" className="h-7 text-xs gap-1" onClick={() => addTab(selectedDatabase)}>
            <Plus className="w-3.5 h-3.5" />
            New Tab
          </Button>
        </>
      )}
    </div>
  );
}
