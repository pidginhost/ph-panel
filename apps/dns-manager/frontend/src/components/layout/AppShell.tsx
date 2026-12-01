import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Toolbar } from "./Toolbar";
import { StatusBar } from "./StatusBar";
import { Sidebar } from "./Sidebar";
import { WelcomeView } from "./WelcomeView";
import { TitleBar } from "./TitleBar";
import { RecordTable } from "../records/RecordTable";
import { DialogManager } from "../dialogs/DialogManager";
import { useConnectionStore } from "../../stores/connection.store";
import { useDNSStore } from "../../stores/dns.store";
import { isDesktop } from "../../lib/runtime";
import { Toaster } from "sonner";
import { Sheet, SheetContent } from "@phpanel/ui/components/sheet";
import { useMediaQuery } from "@phpanel/ui/lib/hooks";
import { Button } from "@phpanel/ui/components/button";
import { PanelLeft, Loader2 } from "lucide-react";

export function AppShell() {
  const { t } = useTranslation();
  const connected = useConnectionStore((s) => s.connected);
  const isConnecting = useConnectionStore((s) => s.isConnecting);
  const selectedZone = useDNSStore((s) => s.selectedZone);
  const isLoadingZones = useDNSStore((s) => s.isLoading);
  const isWide = useMediaQuery("(min-width: 768px)");
  const [sidebarOpen, setSidebarOpen] = useState(false);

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
          {connected && selectedZone && <Toolbar />}
          {!isWide && !(connected && selectedZone) && (
            <div className="flex items-center px-2 py-1 border-b">
              <Button variant="ghost" size="icon-sm" onClick={() => setSidebarOpen(true)}>
                <PanelLeft className="h-4 w-4" />
              </Button>
            </div>
          )}
          <div className="flex-1 min-h-0">
            {isConnecting ? (
              <div className="flex flex-col items-center justify-center h-full gap-2 text-muted-foreground">
                <Loader2 className="h-6 w-6 animate-spin" />
                <p className="text-sm">{t("connecting")}</p>
              </div>
            ) : !connected ? (
              isDesktop ? (
                <WelcomeView />
              ) : (
                <div className="flex items-center justify-center h-full text-muted-foreground">
                  <p className="text-sm">{t("connecting")}</p>
                </div>
              )
            ) : isLoadingZones ? (
              <div className="flex flex-col items-center justify-center h-full gap-2 text-muted-foreground">
                <Loader2 className="h-6 w-6 animate-spin" />
                <p className="text-sm">{t("loadingZones")}</p>
              </div>
            ) : !selectedZone ? (
              <div className="flex items-center justify-center h-full text-muted-foreground">
                <p className="text-sm">{t("selectZone")}</p>
              </div>
            ) : (
              <RecordTable />
            )}
          </div>
          {connected && selectedZone && <StatusBar />}
        </div>
      </div>
      <DialogManager />
      <Toaster position="bottom-right" richColors />
    </div>
  );
}
