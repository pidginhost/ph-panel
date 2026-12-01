import { useTranslation } from "react-i18next";
import { useNavigation } from "../../hooks/useNavigation";
import { useUiStore } from "../../stores/ui.store";
import { useFileStore } from "../../stores/file.store";
import { useConnectionStore } from "../../stores/connection.store";
import { PathBreadcrumb } from "./Breadcrumb";
import { IconButton } from "../common/IconButton";
import { Input } from "@phpanel/ui/components/input";
import { Separator } from "@phpanel/ui/components/separator";
import {
  ArrowLeft,
  ArrowRight,
  ArrowUp,
  RefreshCw,
  PieChart,
  LayoutList,
  LayoutGrid,
  Eye,
  EyeOff,
  Search,
  FilePlus,
  FolderPlus,
} from "lucide-react";

export function Toolbar() {
  const { t } = useTranslation();
  const { goBack, goForward, goUp, refresh, canGoBack, canGoForward } =
    useNavigation();
  const viewMode = useUiStore((s) => s.viewMode);
  const setViewMode = useUiStore((s) => s.setViewMode);
  const showHidden = useUiStore((s) => s.showHidden);
  const toggleShowHidden = useUiStore((s) => s.toggleShowHidden);
  const openDialog = useUiStore((s) => s.openDialog);
  const searchQuery = useUiStore((s) => s.searchQuery);
  const setSearchQuery = useUiStore((s) => s.setSearchQuery);
  const currentPath = useFileStore((s) => s.currentPath);
  const activeConnection = useConnectionStore((s) => s.activeConnection);
  const directoryUsageAvailable = useConnectionStore(
    (s) => s.capabilities.directory_usage,
  );
  const rootPath = activeConnection?.root_path || "/";

  return (
    <div className="flex items-center gap-1 px-2 py-1.5 border-b bg-background">
      <div className="flex items-center gap-0.5">
        <IconButton
          icon={ArrowLeft}
          tooltip={t("back")}
          onClick={goBack}
          disabled={!canGoBack}
        />
        <IconButton
          icon={ArrowRight}
          tooltip={t("forward")}
          onClick={goForward}
          disabled={!canGoForward}
        />
        <IconButton
          icon={ArrowUp}
          tooltip={t("upToParentFolder")}
          onClick={goUp}
          disabled={currentPath === rootPath}
        />
        <IconButton icon={RefreshCw} tooltip={t("refresh")} onClick={refresh} />
        {directoryUsageAvailable && (
          <IconButton
            icon={PieChart}
            tooltip={t("diskUsage.title")}
            onClick={() => openDialog("diskUsage")}
          />
        )}
      </div>

      <Separator orientation="vertical" className="h-5 mx-1" />

      <div className="flex-1 min-w-0">
        <PathBreadcrumb />
      </div>

      <Separator orientation="vertical" className="h-5 mx-1" />

      <div className="relative w-48">
        <Search className="absolute left-2 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-muted-foreground" />
        <Input
          placeholder={t("filter")}
          className="h-7 pl-7 text-sm"
          value={searchQuery}
          onChange={(e) => setSearchQuery(e.target.value)}
        />
      </div>

      <Separator orientation="vertical" className="h-5 mx-1" />

      <div className="flex items-center gap-0.5">
        <IconButton
          icon={showHidden ? Eye : EyeOff}
          tooltip={showHidden ? t("hideHiddenFiles") : t("showHiddenFiles")}
          onClick={toggleShowHidden}
        />

        <Separator orientation="vertical" className="h-5 mx-1" />

        <IconButton
          icon={LayoutList}
          tooltip={t("listView")}
          onClick={() => setViewMode("list")}
          active={viewMode === "list"}
        />
        <IconButton
          icon={LayoutGrid}
          tooltip={t("gridView")}
          onClick={() => setViewMode("grid")}
          active={viewMode === "grid"}
        />

        <Separator orientation="vertical" className="h-5 mx-1" />

        <IconButton
          icon={FilePlus}
          tooltip={t("newFile")}
          onClick={() => openDialog("createFile")}
        />
        <IconButton
          icon={FolderPlus}
          tooltip={t("newFolder")}
          onClick={() => openDialog("createFolder")}
        />
      </div>
    </div>
  );
}
