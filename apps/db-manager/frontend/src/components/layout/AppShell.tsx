import { useState, useEffect } from "react";
import { Toaster } from "sonner";
import { TitleBar } from "./TitleBar";
import { StatusBar } from "./StatusBar";
import { Toolbar } from "./Toolbar";
import { DatabaseTree } from "../sidebar/DatabaseTree";
import { ConnectionList } from "../connections/ConnectionList";
import { DataGrid } from "../data/DataGrid";
import { EditorPanel } from "../editor/EditorPanel";
import { TableStructure } from "../structure/TableStructure";
import { ExtensionsPanel } from "../extensions/ExtensionsPanel";
import { SlowQueriesPanel } from "../slow/SlowQueriesPanel";
import { DialogManager } from "../dialogs/DialogManager";
import { useUiStore } from "../../stores/ui.store";
import { useConnectionStore } from "../../stores/connection.store";
import { getDatabaseAPI } from "../../lib/client";
import { isDesktop } from "../../lib/runtime";
import { Button } from "@phpanel/ui/components/button";
import { Plus, Unplug, Table2, Database, Code, Package, PlugZap, PanelLeft, Activity } from "lucide-react";
import { cn } from "@phpanel/ui/lib/utils";
import { Sheet, SheetContent } from "@phpanel/ui/components/sheet";
import { useMediaQuery } from "@phpanel/ui/lib/hooks";

export function AppShell() {
  const { activeView, setActiveView, sidebarWidth, openDialog } = useUiStore();
  const { connected, disconnect } = useConnectionStore();
  const isWide = useMediaQuery("(min-width: 768px)");
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [hasExtensions, setHasExtensions] = useState(false);

  useEffect(() => {
    if (connected) {
      getDatabaseAPI().supportsExtensions().then(setHasExtensions).catch(() => setHasExtensions(false));
    } else {
      setHasExtensions(false);
    }
  }, [connected]);

  const sidebarContent = (
    <div className="flex flex-col h-full overflow-hidden">
      {isDesktop && (
        <div className="flex items-center gap-1 p-2 border-b">
          <Button
            variant="outline"
            size="sm"
            className="flex-1 h-7 text-xs gap-1"
            onClick={() => openDialog("connection")}
          >
            <Plus className="w-3.5 h-3.5" />
            New Connection
          </Button>
          {connected && (
            <Button
              variant="ghost"
              size="sm"
              className="h-7 text-xs gap-1 text-muted-foreground"
              onClick={() => disconnect()}
            >
              <Unplug className="w-3.5 h-3.5" />
            </Button>
          )}
        </div>
      )}
      {isDesktop && !connected ? <ConnectionList /> : <DatabaseTree />}
    </div>
  );

  return (
    <div className="h-screen flex flex-col bg-background text-foreground overflow-hidden">
      <TitleBar />

      <div className="flex-1 flex overflow-hidden">
        {isWide ? (
          <div
            className="border-r flex flex-col shrink-0 overflow-hidden"
            style={{ width: sidebarWidth }}
          >
            {sidebarContent}
          </div>
        ) : (
          <Sheet open={sidebarOpen} onOpenChange={setSidebarOpen}>
            <SheetContent side="left" className="p-0 w-64" showCloseButton={false}>
              {sidebarContent}
            </SheetContent>
          </Sheet>
        )}

        {/* Main content */}
        <div className="flex-1 flex flex-col overflow-hidden">
          {connected ? (
            <>
              {/* View tabs — only when connected */}
              <div className="flex items-center border-b bg-background shrink-0">
                {!isWide && (
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    className="ml-1"
                    onClick={() => setSidebarOpen(true)}
                  >
                    <PanelLeft className="w-4 h-4" />
                  </Button>
                )}
                <ViewTab
                  active={activeView === "data"}
                  onClick={() => setActiveView("data")}
                  icon={<Table2 className="w-3.5 h-3.5" />}
                  label="Data"
                />
                <ViewTab
                  active={activeView === "structure"}
                  onClick={() => setActiveView("structure")}
                  icon={<Database className="w-3.5 h-3.5" />}
                  label="Structure"
                />
                <ViewTab
                  active={activeView === "query"}
                  onClick={() => setActiveView("query")}
                  icon={<Code className="w-3.5 h-3.5" />}
                  label="SQL"
                />
                <ViewTab
                  active={activeView === "slow"}
                  onClick={() => setActiveView("slow")}
                  icon={<Activity className="w-3.5 h-3.5" />}
                  label="Slow"
                />
                {hasExtensions && (
                  <ViewTab
                    active={activeView === "extensions"}
                    onClick={() => setActiveView("extensions")}
                    icon={<Package className="w-3.5 h-3.5" />}
                    label="Extensions"
                  />
                )}
              </div>

              {/* Context toolbar */}
              <Toolbar />

              {/* Active view */}
              {activeView === "data" && <DataGrid />}
              {activeView === "structure" && <TableStructure />}
              {activeView === "query" && <EditorPanel />}
              {activeView === "slow" && <SlowQueriesPanel />}
              {activeView === "extensions" && <ExtensionsPanel />}
            </>
          ) : (
            /* Welcome screen when not connected */
            <div className="flex-1 flex flex-col items-center justify-center gap-4 text-center p-8">
              {!isWide && (
                <Button
                  variant="ghost"
                  size="icon-sm"
                  className="absolute top-2 left-2"
                  onClick={() => setSidebarOpen(true)}
                >
                  <PanelLeft className="w-4 h-4" />
                </Button>
              )}
              <PlugZap className="w-12 h-12 text-muted-foreground/30" />
              <div>
                <h2 className="text-lg font-medium">PH Panel Database Manager</h2>
                <p className="text-sm text-muted-foreground mt-1">
                  Select a saved connection or create a new one to get started
                </p>
              </div>
              {isDesktop && (
                <Button
                  size="sm"
                  className="gap-1"
                  onClick={() => openDialog("connection")}
                >
                  <Plus className="w-4 h-4" />
                  New Connection
                </Button>
              )}
            </div>
          )}
        </div>
      </div>

      <StatusBar />
      <DialogManager />
      <Toaster position="bottom-right" />
    </div>
  );
}

function ViewTab({
  active,
  onClick,
  icon,
  label,
}: {
  active: boolean;
  onClick: () => void;
  icon: React.ReactNode;
  label: string;
}) {
  return (
    <button
      className={cn(
        "flex items-center gap-1.5 px-4 py-2 text-xs font-medium border-b-2 transition-colors",
        active
          ? "border-primary text-foreground"
          : "border-transparent text-muted-foreground hover:text-foreground hover:border-border",
      )}
      onClick={onClick}
    >
      {icon}
      {label}
    </button>
  );
}
