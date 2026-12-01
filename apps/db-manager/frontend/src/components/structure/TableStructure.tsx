import { useEffect, useState, useCallback } from "react";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@phpanel/ui/components/tabs";
import { Button } from "@phpanel/ui/components/button";
import { Plus } from "lucide-react";
import { getDatabaseAPI } from "../../lib/client";
import { useTableStore } from "../../stores/table.store";
import { AddColumnDialog } from "../dialogs/AddColumnDialog";
import type { ColumnInfo, IndexInfo, ForeignKeyInfo } from "../../lib/types";

export function TableStructure() {
  const { activeDatabase, activeTable } = useTableStore();
  const [columns, setColumns] = useState<ColumnInfo[]>([]);
  const [indexes, setIndexes] = useState<IndexInfo[]>([]);
  const [foreignKeys, setForeignKeys] = useState<ForeignKeyInfo[]>([]);
  const [ddl, setDdl] = useState("");
  const [loading, setLoading] = useState(false);
  const [addColumnOpen, setAddColumnOpen] = useState(false);

  const loadStructure = useCallback(() => {
    if (!activeDatabase || !activeTable) return;
    setLoading(true);

    const api = getDatabaseAPI();
    Promise.all([
      api.listColumns(activeDatabase, activeTable),
      api.listIndexes(activeDatabase, activeTable),
      api.listForeignKeys(activeDatabase, activeTable),
      api.getTableDDL(activeDatabase, activeTable).catch(() => ""),
    ]).then(([cols, idxs, fks, ddlStr]) => {
      setColumns(cols || []);
      setIndexes(idxs || []);
      setForeignKeys(fks || []);
      setDdl(ddlStr);
      setLoading(false);
    });
  }, [activeDatabase, activeTable]);

  useEffect(() => {
    loadStructure();
  }, [loadStructure]);

  if (!activeTable) {
    return (
      <div className="flex-1 flex items-center justify-center text-muted-foreground text-sm">
        Select a table to view its structure
      </div>
    );
  }

  if (loading) {
    return (
      <div className="flex-1 flex items-center justify-center text-muted-foreground text-sm">
        Loading structure...
      </div>
    );
  }

  return (
    <div className="flex-1 overflow-auto p-3">
      <Tabs defaultValue="columns">
        <TabsList className="h-8">
          <TabsTrigger value="columns" className="text-xs">Columns ({columns.length})</TabsTrigger>
          <TabsTrigger value="indexes" className="text-xs">Indexes ({indexes.length})</TabsTrigger>
          <TabsTrigger value="fk" className="text-xs">Foreign Keys ({foreignKeys.length})</TabsTrigger>
          <TabsTrigger value="ddl" className="text-xs">DDL</TabsTrigger>
        </TabsList>

        <TabsContent value="columns" className="mt-2">
          <div className="flex justify-end mb-2">
            <Button
              variant="outline"
              size="sm"
              className="h-7 text-xs gap-1"
              onClick={() => setAddColumnOpen(true)}
            >
              <Plus className="w-3.5 h-3.5" />
              Add Column
            </Button>
          </div>
          <table className="w-full text-xs">
            <thead>
              <tr className="border-b bg-muted/50">
                <th className="text-left p-2">#</th>
                <th className="text-left p-2">Name</th>
                <th className="text-left p-2">Type</th>
                <th className="text-left p-2">Nullable</th>
                <th className="text-left p-2">Default</th>
                <th className="text-left p-2">PK</th>
                <th className="text-left p-2">Auto Inc</th>
                <th className="text-left p-2">Comment</th>
              </tr>
            </thead>
            <tbody>
              {columns.map((col) => (
                <tr key={col.name} className="border-b hover:bg-muted/30">
                  <td className="p-2 text-muted-foreground">{col.ordinal_position}</td>
                  <td className="p-2 font-medium">{col.name}</td>
                  <td className="p-2 font-mono">{col.data_type}</td>
                  <td className="p-2">{col.nullable ? "YES" : "NO"}</td>
                  <td className="p-2 text-muted-foreground">{col.default_value ?? ""}</td>
                  <td className="p-2">{col.is_primary_key ? "PK" : ""}</td>
                  <td className="p-2">{col.is_auto_increment ? "AI" : ""}</td>
                  <td className="p-2 text-muted-foreground">{col.comment}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </TabsContent>

        <TabsContent value="indexes" className="mt-2">
          <table className="w-full text-xs">
            <thead>
              <tr className="border-b bg-muted/50">
                <th className="text-left p-2">Name</th>
                <th className="text-left p-2">Columns</th>
                <th className="text-left p-2">Unique</th>
                <th className="text-left p-2">Type</th>
              </tr>
            </thead>
            <tbody>
              {indexes.map((idx) => (
                <tr key={idx.name} className="border-b hover:bg-muted/30">
                  <td className="p-2 font-medium">{idx.name}</td>
                  <td className="p-2 font-mono">{idx.columns.join(", ")}</td>
                  <td className="p-2">{idx.is_unique ? "YES" : "NO"}</td>
                  <td className="p-2">{idx.type}</td>
                </tr>
              ))}
              {indexes.length === 0 && (
                <tr><td colSpan={4} className="p-4 text-center text-muted-foreground">No indexes</td></tr>
              )}
            </tbody>
          </table>
        </TabsContent>

        <TabsContent value="fk" className="mt-2">
          <table className="w-full text-xs">
            <thead>
              <tr className="border-b bg-muted/50">
                <th className="text-left p-2">Name</th>
                <th className="text-left p-2">Columns</th>
                <th className="text-left p-2">References</th>
                <th className="text-left p-2">On Delete</th>
                <th className="text-left p-2">On Update</th>
              </tr>
            </thead>
            <tbody>
              {foreignKeys.map((fk) => (
                <tr key={fk.name} className="border-b hover:bg-muted/30">
                  <td className="p-2 font-medium">{fk.name}</td>
                  <td className="p-2 font-mono">{fk.columns.join(", ")}</td>
                  <td className="p-2 font-mono">
                    {fk.ref_table}({fk.ref_columns.join(", ")})
                  </td>
                  <td className="p-2">{fk.on_delete}</td>
                  <td className="p-2">{fk.on_update}</td>
                </tr>
              ))}
              {foreignKeys.length === 0 && (
                <tr><td colSpan={5} className="p-4 text-center text-muted-foreground">No foreign keys</td></tr>
              )}
            </tbody>
          </table>
        </TabsContent>

        <TabsContent value="ddl" className="mt-2">
          <pre className="p-4 bg-muted/50 rounded text-xs font-mono whitespace-pre-wrap overflow-auto max-h-[500px]">
            {ddl || "DDL not available"}
          </pre>
        </TabsContent>
      </Tabs>

      <AddColumnDialog
        open={addColumnOpen}
        onClose={() => setAddColumnOpen(false)}
        database={activeDatabase}
        table={activeTable}
        onSuccess={loadStructure}
      />
    </div>
  );
}
