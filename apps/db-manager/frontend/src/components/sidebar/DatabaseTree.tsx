import { useEffect, useState } from "react";
import {
  ChevronRight,
  ChevronDown,
  Database,
  Table2,
  Eye,
  Cog,
  Plus,
  Trash2,
  RefreshCw,
  Copy,
  Loader2,
  Download,
  Upload,
} from "lucide-react";
import { toast } from "sonner";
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
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Label } from "@phpanel/ui/components/label";
import { useDatabaseStore } from "../../stores/database.store";
import { useTableStore } from "../../stores/table.store";
import { useUiStore } from "../../stores/ui.store";
import { useConnectionStore } from "../../stores/connection.store";
import { getDatabaseAPI } from "../../lib/client";
import { cn } from "@phpanel/ui/lib/utils";

export function DatabaseTree() {
  const { connected } = useConnectionStore();
  const {
    databases,
    selectedDatabase,
    tables,
    views,
    routines,
    expandedNodes,
    isLoadingTables,
    fetchDatabases,
    selectDatabase,
    toggleNode,
  } = useDatabaseStore();
  const { openTable } = useTableStore();
  const { setActiveView, openDialog } = useUiStore();
  const [importDb, setImportDb] = useState<string | null>(null);
  const [dropFirst, setDropFirst] = useState(false);
  const [exporting, setExporting] = useState<string | null>(null);
  const [importing, setImporting] = useState(false);

  async function handleExport(dbName: string) {
    setExporting(dbName);
    const toastId = toast.loading(`Exporting ${dbName}...`);
    try {
      const path = await getDatabaseAPI().exportDatabase(dbName);
      if (path) {
        toast.success(`Exported to ${path.split("/").pop()}`, { id: toastId });
      } else {
        toast.dismiss(toastId);
      }
    } catch (err) {
      toast.error(`Export failed: ${err}`, { id: toastId });
    } finally {
      setExporting(null);
    }
  }

  async function handleImport() {
    if (!importDb) return;
    setImporting(true);
    const toastId = toast.loading(`Importing into ${importDb}...`);
    try {
      const count = await getDatabaseAPI().importDatabase(importDb, dropFirst);
      if (count > 0) {
        toast.success(`Imported ${count} table${count > 1 ? "s" : ""}`, { id: toastId });
        selectDatabase(importDb);
        fetchDatabases();
      } else {
        toast.dismiss(toastId);
      }
    } catch (err) {
      toast.error(`Import failed: ${err}`, { id: toastId });
    } finally {
      setImportDb(null);
      setDropFirst(false);
      setImporting(false);
    }
  }

  useEffect(() => {
    if (connected) {
      fetchDatabases();
    }
  }, [connected, fetchDatabases]);

  if (!connected) {
    return (
      <div className="flex-1 flex items-center justify-center p-4 text-sm text-muted-foreground">
        Connect to a database to browse
      </div>
    );
  }

  const handleTableClick = (db: string, tableName: string) => {
    openTable(db, tableName);
    setActiveView("data");
  };

  return (
    <div className="flex-1 overflow-y-auto text-sm select-none">
      {/* Create database button */}
      <div className="px-2 py-1 border-b">
        <button
          onClick={() => openDialog("create-database")}
          className="flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground w-full px-1 py-0.5 rounded"
        >
          <Plus className="w-3 h-3" /> New Database
        </button>
      </div>

      {databases.map((db) => {
        const isExpanded = expandedNodes.has(db.name);
        const isSelected = selectedDatabase === db.name;

        return (
          <div key={db.name}>
            {/* Database node */}
            <ContextMenu>
              <ContextMenuTrigger asChild>
                <button
                  className={cn(
                    "flex items-center gap-1 w-full px-2 py-1 hover:bg-accent/50 text-left",
                    isSelected && "bg-accent",
                  )}
                  onClick={() => {
                    if (!isExpanded) {
                      selectDatabase(db.name);
                    }
                    toggleNode(db.name);
                  }}
                >
                  {isExpanded ? (
                    <ChevronDown className="w-3.5 h-3.5 shrink-0" />
                  ) : (
                    <ChevronRight className="w-3.5 h-3.5 shrink-0" />
                  )}
                  <Database className="w-3.5 h-3.5 shrink-0 text-blue-500" />
                  <span className="truncate">{db.name}</span>
                  {db.table_count > 0 && (
                    <span className="ml-auto text-xs text-muted-foreground">{db.table_count}</span>
                  )}
                </button>
              </ContextMenuTrigger>
              <ContextMenuContent className="w-48 rounded-xl">
                <ContextMenuItem onClick={() => openDialog("create-table", { database: db.name })}>
                  <Plus className="mr-2 h-4 w-4" />
                  New Table
                </ContextMenuItem>
                <ContextMenuSeparator />
                <ContextMenuItem onClick={() => {
                  selectDatabase(db.name);
                  fetchDatabases();
                }}>
                  <RefreshCw className="mr-2 h-4 w-4" />
                  Refresh
                </ContextMenuItem>
                <ContextMenuItem onClick={() => navigator.clipboard.writeText(db.name)}>
                  <Copy className="mr-2 h-4 w-4" />
                  Copy Name
                </ContextMenuItem>
                <ContextMenuSeparator />
                <ContextMenuItem
                  disabled={exporting !== null}
                  onClick={() => handleExport(db.name)}
                >
                  {exporting === db.name ? (
                    <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                  ) : (
                    <Download className="mr-2 h-4 w-4" />
                  )}
                  Export Database
                </ContextMenuItem>
                <ContextMenuItem
                  disabled={importing}
                  onClick={() => { setImportDb(db.name); setDropFirst(false); }}
                >
                  <Upload className="mr-2 h-4 w-4" />
                  Import Database
                </ContextMenuItem>
                <ContextMenuSeparator />
                <ContextMenuItem
                  onClick={() => openDialog("drop-database", { database: db.name })}
                  className="text-destructive focus:text-destructive"
                >
                  <Trash2 className="mr-2 h-4 w-4" />
                  Drop Database
                </ContextMenuItem>
              </ContextMenuContent>
            </ContextMenu>

            {/* Expanded database contents */}
            {isExpanded && isSelected && isLoadingTables && (
              <div className="flex items-center gap-2 ml-6 py-2 text-xs text-muted-foreground">
                <Loader2 className="w-3 h-3 animate-spin" />
                Loading...
              </div>
            )}
            {isExpanded && isSelected && !isLoadingTables && (
              <div className="ml-4">
                {/* Tables group */}
                <TreeGroup
                  nodeId={`${db.name}/tables`}
                  label={`Tables (${tables.length})`}
                  icon={<Table2 className="w-3.5 h-3.5 text-green-500" />}
                  isExpanded={expandedNodes.has(`${db.name}/tables`)}
                  onToggle={() => toggleNode(`${db.name}/tables`)}
                >
                  {tables.map((t) => (
                    <button
                      key={t.name}
                      className="flex items-center gap-1 w-full px-2 py-0.5 hover:bg-accent/50 text-left ml-4"
                      onClick={() => handleTableClick(db.name, t.name)}
                    >
                      <Table2 className="w-3 h-3 text-muted-foreground shrink-0" />
                      <span className="truncate">{t.name}</span>
                      <span className="ml-auto text-xs text-muted-foreground">
                        {t.row_count.toLocaleString()}
                      </span>
                    </button>
                  ))}
                  <button
                    className="flex items-center gap-1 w-full px-2 py-0.5 text-xs text-muted-foreground hover:text-foreground ml-4"
                    onClick={() => openDialog("create-table", { database: db.name })}
                  >
                    <Plus className="w-3 h-3" /> New Table
                  </button>
                </TreeGroup>

                {/* Views group */}
                {views.length > 0 && (
                  <TreeGroup
                    nodeId={`${db.name}/views`}
                    label={`Views (${views.length})`}
                    icon={<Eye className="w-3.5 h-3.5 text-purple-500" />}
                    isExpanded={expandedNodes.has(`${db.name}/views`)}
                    onToggle={() => toggleNode(`${db.name}/views`)}
                  >
                    {views.map((v) => (
                      <button
                        key={v.name}
                        className="flex items-center gap-1 w-full px-2 py-0.5 hover:bg-accent/50 text-left ml-4"
                        onClick={() => handleTableClick(db.name, v.name)}
                      >
                        <Eye className="w-3 h-3 text-muted-foreground shrink-0" />
                        <span className="truncate">{v.name}</span>
                      </button>
                    ))}
                  </TreeGroup>
                )}

                {/* Routines group */}
                {routines.length > 0 && (
                  <TreeGroup
                    nodeId={`${db.name}/routines`}
                    label={`Routines (${routines.length})`}
                    icon={<Cog className="w-3.5 h-3.5 text-orange-500" />}
                    isExpanded={expandedNodes.has(`${db.name}/routines`)}
                    onToggle={() => toggleNode(`${db.name}/routines`)}
                  >
                    {routines.map((r) => (
                      <div
                        key={r.name}
                        className="flex items-center gap-1 px-2 py-0.5 ml-4 text-muted-foreground"
                      >
                        <Cog className="w-3 h-3 shrink-0" />
                        <span className="truncate">{r.name}</span>
                        <span className="text-xs ml-auto">{r.type}</span>
                      </div>
                    ))}
                  </TreeGroup>
                )}
              </div>
            )}
          </div>
        );
      })}

      {databases.length === 0 && (
        <div className="px-4 py-8 text-center text-muted-foreground text-xs">
          No databases found
        </div>
      )}

      <AlertDialog open={importDb !== null} onOpenChange={(open) => !open && setImportDb(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Import into "{importDb}"</AlertDialogTitle>
            <AlertDialogDescription>
              Select a ZIP file exported from PH Panel DB Manager. Tables and data will be imported into the database.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <div className="flex items-center gap-2 py-2">
            <Checkbox
              id="drop-first"
              checked={dropFirst}
              onCheckedChange={(v) => setDropFirst(v === true)}
            />
            <Label htmlFor="drop-first" className="text-sm">
              Drop existing tables before importing
            </Label>
          </div>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={handleImport}>
              Choose File & Import
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function TreeGroup({
  label,
  icon,
  isExpanded,
  onToggle,
  children,
}: {
  nodeId?: string;
  label: string;
  icon: React.ReactNode;
  isExpanded: boolean;
  onToggle: () => void;
  children: React.ReactNode;
}) {
  return (
    <div>
      <button
        className="flex items-center gap-1 w-full px-2 py-0.5 hover:bg-accent/50 text-left"
        onClick={onToggle}
      >
        {isExpanded ? (
          <ChevronDown className="w-3 h-3 shrink-0" />
        ) : (
          <ChevronRight className="w-3 h-3 shrink-0" />
        )}
        {icon}
        <span className="text-xs">{label}</span>
      </button>
      {isExpanded && children}
    </div>
  );
}
