import { useUiStore } from "../../stores/ui.store";
import { ConnectionDialog } from "../connections/ConnectionDialog";
import { CreateDatabaseDialog } from "./CreateDatabaseDialog";
import { DropConfirmDialog } from "./DropConfirmDialog";
import { CreateTableDialog } from "./CreateTableDialog";
import { ExportDialog } from "./ExportDialog";
import type { Connection } from "../../lib/types";

export function DialogManager() {
  const { activeDialog, dialogProps, closeDialog } = useUiStore();

  return (
    <>
      <ConnectionDialog
        open={activeDialog === "connection"}
        onClose={closeDialog}
        editConnection={dialogProps.editConnection as Connection | undefined}
      />
      <CreateDatabaseDialog
        open={activeDialog === "create-database"}
        onClose={closeDialog}
      />
      <DropConfirmDialog
        open={activeDialog === "drop-database" || activeDialog === "drop-table"}
        onClose={closeDialog}
        type={activeDialog === "drop-database" ? "database" : "table"}
        name={(dialogProps.database || dialogProps.table || "") as string}
        database={(dialogProps.database || "") as string}
      />
      <CreateTableDialog
        open={activeDialog === "create-table"}
        onClose={closeDialog}
        database={(dialogProps.database || "") as string}
      />
      <ExportDialog
        open={activeDialog === "export"}
        onClose={closeDialog}
      />
    </>
  );
}
