import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Toolbar } from "./Toolbar";
import { StatusBar } from "./StatusBar";
import { Sidebar } from "./Sidebar";
import { WelcomeView } from "./WelcomeView";
import { FileList } from "../files/FileList";
import { FileGrid } from "../files/FileGrid";
import { DialogManager } from "../dialogs/DialogManager";
import { TitleBar } from "./TitleBar";
import { LogPanel } from "./LogPanel";
import { useConnectionStore } from "../../stores/connection.store";
import { useUiStore } from "../../stores/ui.store";
import { useDropStore } from "../../stores/drop.store";
import { useFileDrop } from "../../hooks/useFileDrop";
import { useFileStore } from "../../stores/file.store";
import { isDesktop } from "../../lib/runtime";
import { Toaster } from "sonner";
import { Sheet, SheetContent } from "@phpanel/ui/components/sheet";
import { useMediaQuery } from "@phpanel/ui/lib/hooks";
import { Button } from "@phpanel/ui/components/button";
import { Download, PanelLeft } from "lucide-react";

export function AppShell() {
  const { t } = useTranslation();
  const connected = useConnectionStore((s) => s.connected);
  const viewMode = useUiStore((s) => s.viewMode);
  const isDragging = useDropStore((s) => s.isDragging);
  const draggedPaths = useDropStore((s) => s.draggedPaths);
  const dropTargetPath = useDropStore((s) => s.dropTargetPath);
  const isExternalDrag = isDragging && draggedPaths === null;
  const currentPath = useFileStore((s) => s.currentPath);
  useFileDrop();
  const isWide = useMediaQuery("(min-width: 768px)");
  const [sidebarOpen, setSidebarOpen] = useState(false);

  const dropLabel = dropTargetPath
    ? dropTargetPath.split("/").pop() || dropTargetPath
    : currentPath.split("/").pop() || currentPath;

  return (
    <div className="flex flex-col h-screen bg-background text-foreground">
      {isDesktop && <TitleBar />}
      <div className="flex flex-1 min-h-0">
        {isWide ? (
          <Sidebar />
        ) : (
          <Sheet open={sidebarOpen} onOpenChange={setSidebarOpen}>
            <SheetContent side="left" className="p-0 w-56" showCloseButton={false}>
              <Sidebar />
            </SheetContent>
          </Sheet>
        )}
        <div className="flex flex-col flex-1 min-w-0">
          {connected && <Toolbar />}
          {!isWide && !connected && (
            <div className="flex items-center px-2 py-1 border-b">
              <Button variant="ghost" size="icon-sm" onClick={() => setSidebarOpen(true)}>
                <PanelLeft className="h-4 w-4" />
              </Button>
            </div>
          )}
          <div className="flex-1 min-h-0 relative">
            {!connected ? (
              isDesktop ? (
                <WelcomeView />
              ) : (
                <div className="flex items-center justify-center h-full text-muted-foreground">
                  <p className="text-sm">{t("connecting")}</p>
                </div>
              )
            ) : viewMode === "list" ? (
              <FileList />
            ) : (
              <FileGrid />
            )}
            {isExternalDrag && connected && (
              <div className="absolute inset-0 z-50 pointer-events-none flex items-center justify-center bg-primary/5 border-2 border-dashed border-primary rounded-lg m-1">
                <div className="flex flex-col items-center gap-2 text-primary">
                  <Download className="h-8 w-8" />
                  <span className="text-sm font-medium">
                    {t("dropFilesInto", { folder: dropLabel })}
                  </span>
                </div>
              </div>
            )}
          </div>
          {connected && <StatusBar />}
        </div>
      </div>
      <LogPanel />
      <DialogManager />
      <Toaster position="bottom-right" richColors />
    </div>
  );
}
