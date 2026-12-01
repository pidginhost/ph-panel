import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useFileStore } from "../../stores/file.store";
import { useUiStore } from "../../stores/ui.store";
import { useDropStore } from "../../stores/drop.store";
import { useConnectionStore } from "../../stores/connection.store";
import { useNavigation } from "../../hooks/useNavigation";
import { cn } from "@phpanel/ui";
import { dropTargetClass } from "../../lib/native-drop";
import { ChevronRight, ChevronDown, Folder, FolderOpen, Home } from "lucide-react";

interface TreeNodeProps {
  path: string;
  name: string;
  depth: number;
}

function TreeNode({ path, name, depth }: TreeNodeProps) {
  const expandedDirs = useFileStore((s) => s.expandedDirs);
  const treeChildren = useFileStore((s) => s.treeChildren);
  const toggleTreeDir = useFileStore((s) => s.toggleTreeDir);
  const currentPath = useFileStore((s) => s.currentPath);
  const showHidden = useUiStore((s) => s.showHidden);
  const isInternalDrag = useDropStore((s) => s.isDragging && s.draggedPaths !== null);
  const dropTargetPath = useDropStore((s) => s.dropTargetPath);
  const { navigate } = useNavigation();

  const isExpanded = expandedDirs.has(path);
  const isCurrent = currentPath === path;
  const isDropTarget = isInternalDrag && dropTargetPath === path;
  const children = treeChildren[path];

  function handleToggle(e: React.MouseEvent) {
    e.stopPropagation();
    toggleTreeDir(path, showHidden);
  }

  function handleClick() {
    navigate(path);
    if (!isExpanded) {
      toggleTreeDir(path, showHidden);
    }
  }

  return (
    <div>
      <div
        className={cn(
          "flex items-center gap-1 py-0.5 px-1 rounded-sm cursor-pointer text-sm select-none",
          "hover:bg-sidebar-accent hover:text-sidebar-accent-foreground",
          isCurrent && "bg-sidebar-accent font-medium text-sidebar-accent-foreground",
          dropTargetClass(isDropTarget),
        )}
        style={{ paddingLeft: `${depth * 16 + 8}px` }}
        onClick={handleClick}
        data-drop-path={path}
        data-file-drop-target=""
      >
        <button
          className="p-0 h-4 w-4 flex items-center justify-center shrink-0"
          onClick={handleToggle}
        >
          {isExpanded ? (
            <ChevronDown className="h-3 w-3 transition-transform" />
          ) : (
            <ChevronRight className="h-3 w-3 transition-transform" />
          )}
        </button>
        {isExpanded ? (
          <FolderOpen className="h-3.5 w-3.5 text-blue-500 shrink-0" />
        ) : (
          <Folder className="h-3.5 w-3.5 text-blue-500 shrink-0" />
        )}
        <span className="truncate">{name}</span>
      </div>
      {isExpanded && children && (
        <div>
          {children
            .sort((a, b) =>
              a.name.localeCompare(b.name, undefined, { sensitivity: "base" }),
            )
            .map((child) => (
              <TreeNode
                key={child.path}
                path={child.path}
                name={child.name}
                depth={depth + 1}
              />
            ))}
        </div>
      )}
    </div>
  );
}

export function TreeView() {
  const { t } = useTranslation();
  const connected = useConnectionStore((s) => s.connected);
  const activeConnection = useConnectionStore((s) => s.activeConnection);
  const treeChildren = useFileStore((s) => s.treeChildren);
  const fetchTreeDir = useFileStore((s) => s.fetchTreeDir);
  const showHidden = useUiStore((s) => s.showHidden);

  const rootPath = activeConnection?.root_path || "/";
  const children = treeChildren[rootPath];

  useEffect(() => {
    if (connected) {
      fetchTreeDir(rootPath, showHidden);
    }
  }, [connected, rootPath, fetchTreeDir, showHidden]);

  if (!connected) return null;

  const currentPath = useFileStore((s) => s.currentPath);
  const isInternalDrag = useDropStore((s) => s.isDragging && s.draggedPaths !== null);
  const dropTargetPath = useDropStore((s) => s.dropTargetPath);
  const { navigate } = useNavigation();

  const isRootCurrent = currentPath === rootPath;
  const isRootDropTarget = isInternalDrag && dropTargetPath === rootPath;

  return (
    <div className="overflow-auto py-1">
      <div className="px-3 pb-1 text-xs font-medium text-muted-foreground uppercase tracking-wider">
        {t("folders")}
      </div>
      <div
        className={cn(
          "flex items-center gap-1 py-0.5 px-1 rounded-sm cursor-pointer text-sm select-none",
          "hover:bg-sidebar-accent hover:text-sidebar-accent-foreground",
          isRootCurrent && "bg-sidebar-accent font-medium text-sidebar-accent-foreground",
          dropTargetClass(isRootDropTarget),
        )}
        style={{ paddingLeft: "8px" }}
        onClick={() => navigate(rootPath)}
        data-drop-path={rootPath}
        data-file-drop-target=""
      >
        <Home className="h-3.5 w-3.5 text-muted-foreground shrink-0" />
        <span className="truncate">{t("home")}</span>
      </div>
      {children
        ?.sort((a, b) =>
          a.name.localeCompare(b.name, undefined, { sensitivity: "base" }),
        )
        .map((child) => (
          <TreeNode
            key={child.path}
            path={child.path}
            name={child.name}
            depth={0}
          />
        ))}
    </div>
  );
}
