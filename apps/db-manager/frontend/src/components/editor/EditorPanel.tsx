import { Group, Panel, Separator } from "react-resizable-panels";
import { X, Plus, Loader2, Database } from "lucide-react";
import { SQLEditorComponent } from "./SQLEditor";
import { ResultGrid } from "./ResultGrid";
import { useQueryStore } from "../../stores/query.store";
import { useDatabaseStore } from "../../stores/database.store";
import { cn } from "@phpanel/ui/lib/utils";

export function EditorPanel() {
  const {
    tabs,
    activeTabId,
    addTab,
    closeTab,
    setActiveTab,
    updateTabContent,
  } = useQueryStore();
  const { selectedDatabase } = useDatabaseStore();

  const activeTab = tabs.find((t) => t.id === activeTabId);

  // Auto-sync the active tab's database with the selected database from the sidebar
  const effectiveTab = activeTab
    ? { ...activeTab, database: selectedDatabase || activeTab.database }
    : undefined;

  if (!selectedDatabase) {
    return (
      <div className="flex-1 flex items-center justify-center text-muted-foreground text-sm gap-2">
        <Database className="w-5 h-5" />
        Select a database to run queries
      </div>
    );
  }

  return (
    <div className="flex-1 flex flex-col overflow-hidden">
      {/* Tab bar */}
      <div className="flex items-center border-b bg-muted/30 shrink-0 overflow-x-auto">
        {tabs.map((tab) => (
          <button
            key={tab.id}
            className={cn(
              "flex items-center gap-1.5 px-3 py-1.5 text-xs border-r min-w-0 shrink-0",
              "hover:bg-accent/50",
              tab.id === activeTabId && "bg-background border-b-0",
            )}
            onClick={() => setActiveTab(tab.id)}
          >
            {tab.isExecuting && <Loader2 className="w-3 h-3 animate-spin" />}
            <span className="truncate max-w-[120px]">{tab.title}</span>
            <button
              className="hover:bg-accent rounded p-0.5"
              onClick={(e) => {
                e.stopPropagation();
                closeTab(tab.id);
              }}
            >
              <X className="w-3 h-3" />
            </button>
          </button>
        ))}
        <button
          className="p-1.5 hover:bg-accent/50 text-muted-foreground"
          onClick={() => addTab(selectedDatabase)}
        >
          <Plus className="w-3.5 h-3.5" />
        </button>
      </div>

      {/* Editor + Results split */}
      {effectiveTab && (
        <Group orientation="vertical" className="flex-1">
          <Panel defaultSize="50%" minSize="20%">
            <SQLEditorComponent
              tabId={effectiveTab.id}
              content={effectiveTab.content}
              onChange={(content) => updateTabContent(effectiveTab.id, content)}
            />
          </Panel>
          <Separator className="h-1.5 bg-border hover:bg-primary/20 cursor-row-resize" />
          <Panel defaultSize="50%" minSize="15%">
            <ResultGrid tab={effectiveTab} />
          </Panel>
        </Group>
      )}
    </div>
  );
}
