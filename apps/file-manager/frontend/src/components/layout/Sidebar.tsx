import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useConnectionStore } from "../../stores/connection.store";
import { useNavigationStore } from "../../stores/navigation.store";
import { useFileStore } from "../../stores/file.store";
import { useUiStore } from "../../stores/ui.store";
import { isDesktop } from "../../lib/runtime";
import { getPanelURL } from "../../lib/web-session";
import { TreeView } from "./TreeView";
import { ConnectionDialog } from "../connections/ConnectionDialog";
import { getConnectionsAPI } from "../../lib/client";
import { Button } from "@phpanel/ui/components/button";
import { Separator } from "@phpanel/ui/components/separator";
import { ScrollArea } from "@phpanel/ui/components/scroll-area";
import {
  Tooltip,
  TooltipTrigger,
  TooltipContent,
} from "@phpanel/ui/components/tooltip";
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
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@phpanel/ui/components/context-menu";
import { cn } from "@phpanel/ui";
import {
  Plus,
  HardDrive,
  Server,
  Globe,
  Unplug,
  Pencil,
  Trash2,
  PlugZap,
  PanelTop,
  ArrowLeft,
} from "lucide-react";
import type { Connection } from "../../lib/types";

const protocolIcons: Record<string, typeof HardDrive> = {
  local: HardDrive,
  sftp: Server,
  ftp: Server,
  webdav: Globe,
  cpanel: PanelTop,
  s3: Globe,
};

export function Sidebar() {
  if (!isDesktop) {
    return <WebSidebar />;
  }
  return <DesktopSidebar />;
}

function WebSidebar() {
  const { t } = useTranslation();
  const connected = useConnectionStore((s) => s.connected);
  function handleBackToPanel() {
    const panelURL = getPanelURL();
    if (panelURL) {
      window.location.href = panelURL;
    } else {
      window.close();
    }
  }

  return (
    <div className="flex flex-col h-full border-r bg-muted/30 w-56">
      <div className="px-2 py-2 border-b">
        <Button
          variant="ghost"
          size="sm"
          className="w-full justify-start text-xs"
          onClick={handleBackToPanel}
        >
          <ArrowLeft className="h-3.5 w-3.5 mr-1.5" />
          {t("backToPanel")}
        </Button>
      </div>

      <ScrollArea className="flex-1">
        {connected && <TreeView />}
      </ScrollArea>
    </div>
  );
}

function DesktopSidebar() {
  const { t } = useTranslation();
  const connections = useConnectionStore((s) => s.connections);
  const activeConnection = useConnectionStore((s) => s.activeConnection);
  const connected = useConnectionStore((s) => s.connected);
  const connectStore = useConnectionStore((s) => s.connect);
  const disconnectStore = useConnectionStore((s) => s.disconnect);
  const loadConnections = useConnectionStore((s) => s.loadConnections);
  const showHidden = useUiStore((s) => s.showHidden);
  const resetNav = useNavigationStore((s) => s.reset);
  const resetFiles = useFileStore((s) => s.reset);
  const fetchDirectory = useFileStore((s) => s.fetchDirectory);
  const navTo = useNavigationStore((s) => s.navigateTo);

  const [dialogOpen, setDialogOpen] = useState(false);
  const [editingConnection, setEditingConnection] = useState<Connection | null>(null);
  const [deletingConnection, setDeletingConnection] = useState<Connection | null>(null);

  useEffect(() => {
    loadConnections();
  }, [loadConnections]);

  async function handleConnect(conn: Connection) {
    await connectStore(conn);
    const root = conn.root_path || "/";
    navTo(root);
    fetchDirectory(root, showHidden);
  }

  function handleDisconnect() {
    disconnectStore();
    resetNav();
    resetFiles();
  }

  function handleEdit(conn: Connection) {
    setEditingConnection(conn);
    setDialogOpen(true);
  }

  function handleAdd() {
    setEditingConnection(null);
    setDialogOpen(true);
  }

  async function confirmDeleteConnection() {
    if (!deletingConnection) return;
    try {
      await getConnectionsAPI().deleteConnection(deletingConnection.id);
      if (activeConnection?.id === deletingConnection.id) {
        handleDisconnect();
      }
      await loadConnections();
    } catch {
      // ignore
    }
    setDeletingConnection(null);
  }

  async function handleConnectionSaved() {
    setDialogOpen(false);
    setEditingConnection(null);
    await loadConnections();
  }

  return (
    <div className="flex flex-col h-full border-r bg-muted/30 w-56">
      <div className="flex items-center justify-between px-3 py-2">
        <span className="text-xs font-medium text-muted-foreground uppercase tracking-wider">
          {t("connections")}
        </span>
        <Tooltip>
          <TooltipTrigger asChild>
            <Button
              variant="ghost"
              size="icon"
              className="h-5 w-5"
              onClick={handleAdd}
            >
              <Plus className="h-3.5 w-3.5" />
            </Button>
          </TooltipTrigger>
          <TooltipContent side="right">{t("addConnection")}</TooltipContent>
        </Tooltip>
      </div>

      <ScrollArea className="flex-1">
        <div className="px-1">
          {connections.length === 0 && (
            <div className="px-3 py-6 text-center">
              <p className="text-xs text-muted-foreground mb-2">
                {t("noConnectionsYet")}
              </p>
              <Button variant="outline" size="sm" onClick={handleAdd}>
                <Plus className="h-3.5 w-3.5 mr-1" />
                {t("addConnectionButton")}
              </Button>
            </div>
          )}

          {connections.map((conn) => {
            const Icon = protocolIcons[conn.protocol] || Server;
            const isActive = activeConnection?.id === conn.id;
            return (
              <ContextMenu key={conn.id}>
                <ContextMenuTrigger asChild>
                  <div
                    className={cn(
                      "flex items-center gap-2 px-2 py-1.5 rounded-sm cursor-pointer text-sm",
                      "hover:bg-muted/50",
                      isActive && "bg-accent text-accent-foreground",
                    )}
                    onClick={() => !isActive && handleConnect(conn)}
                  >
                    <Icon className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
                    <span className="truncate flex-1">{conn.name}</span>
                  </div>
                </ContextMenuTrigger>
                <ContextMenuContent className="w-48 rounded-xl">
                  {!isActive && (
                    <ContextMenuItem onClick={() => handleConnect(conn)}>
                      <PlugZap className="mr-2 h-4 w-4" />
                      {t("connect")}
                    </ContextMenuItem>
                  )}
                  {isActive && (
                    <ContextMenuItem onClick={handleDisconnect}>
                      <Unplug className="mr-2 h-4 w-4" />
                      {t("disconnect")}
                    </ContextMenuItem>
                  )}
                  <ContextMenuSeparator />
                  <ContextMenuItem onClick={() => handleEdit(conn)}>
                    <Pencil className="mr-2 h-4 w-4" />
                    {t("edit")}
                  </ContextMenuItem>
                  <ContextMenuSeparator />
                  <ContextMenuItem
                    onClick={() => setDeletingConnection(conn)}
                    className="text-destructive focus:text-destructive"
                  >
                    <Trash2 className="mr-2 h-4 w-4" />
                    {t("delete")}
                  </ContextMenuItem>
                </ContextMenuContent>
              </ContextMenu>
            );
          })}
        </div>

        {connected && (
          <>
            <Separator className="my-2" />
            <TreeView />
          </>
        )}
      </ScrollArea>

      {connected && (
        <div className="border-t px-2 py-1.5">
          <Button
            variant="ghost"
            size="sm"
            className="w-full justify-start text-xs"
            onClick={handleDisconnect}
          >
            <Unplug className="h-3.5 w-3.5 mr-1.5" />
            {t("disconnect")}
          </Button>
        </div>
      )}

      <ConnectionDialog
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        connection={editingConnection}
        onSaved={handleConnectionSaved}
      />

      <AlertDialog
        open={!!deletingConnection}
        onOpenChange={(open) => !open && setDeletingConnection(null)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t("deleteConnectionTitle", { name: deletingConnection?.name })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t("connectionWillBeRemoved")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("cancel")}</AlertDialogCancel>
            <AlertDialogAction
              onClick={confirmDeleteConnection}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {t("delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
