import { useUiStore } from "../../stores/ui.store";
import { CreateDialog } from "./CreateDialog";
import { DiskUsageDialog } from "./DiskUsageDialog";
import { RenameDialog } from "./RenameDialog";
import { DeleteDialog } from "./DeleteDialog";
import { FileViewer } from "../viewers/FileViewer";

export function DialogManager() {
  const activeDialog = useUiStore((s) => s.activeDialog);
  const dialogProps = useUiStore((s) => s.dialogProps);
  const closeDialog = useUiStore((s) => s.closeDialog);

  const open = activeDialog !== null;

  switch (activeDialog) {
    case "createFile":
      return (
        <CreateDialog
          open={open}
          onOpenChange={(v) => !v && closeDialog()}
          type="file"
        />
      );
    case "createFolder":
      return (
        <CreateDialog
          open={open}
          onOpenChange={(v) => !v && closeDialog()}
          type="folder"
        />
      );
    case "rename":
      return (
        <RenameDialog
          open={open}
          onOpenChange={(v) => !v && closeDialog()}
          filePath={dialogProps.path || ""}
          currentName={dialogProps.name || ""}
        />
      );
    case "delete":
      return (
        <DeleteDialog
          open={open}
          onOpenChange={(v) => !v && closeDialog()}
          paths={dialogProps.paths || []}
        />
      );
    case "openFile":
      return (
        <FileViewer
          open={open}
          onOpenChange={(v) => !v && closeDialog()}
          path={dialogProps.path || ""}
        />
      );
    case "diskUsage":
      return (
        <DiskUsageDialog
          open={open}
          onOpenChange={(v) => !v && closeDialog()}
        />
      );
    default:
      return null;
  }
}
