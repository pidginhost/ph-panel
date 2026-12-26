import { useUiStore } from "../../stores/ui.store";
import { useDNSStore } from "../../stores/dns.store";
import { getDNSAPI } from "../../lib/client";
import { RecordForm } from "../records/RecordForm";
import { DeleteDialog } from "./DeleteDialog";
import { ImportDialog } from "./ImportDialog";
import { ExportDialog } from "./ExportDialog";
import { toast } from "sonner";
import { useTranslation } from "react-i18next";
import type { DNSRecord, RecordInput } from "../../lib/types";

export function DialogManager() {
  const { t } = useTranslation();
  const activeDialog = useUiStore((s) => s.activeDialog);
  const dialogProps = useUiStore((s) => s.dialogProps);
  const closeDialog = useUiStore((s) => s.closeDialog);
  const selectedZone = useDNSStore((s) => s.selectedZone);
  const fetchRecords = useDNSStore((s) => s.fetchRecords);

  const record = dialogProps.record as DNSRecord | undefined;

  async function handleCreateRecord(input: RecordInput) {
    if (!selectedZone) return;
    await getDNSAPI().createRecord(selectedZone.id, input);
    toast.success(t("recordCreated"));
    fetchRecords(selectedZone.id);
  }

  async function handleUpdateRecord(input: RecordInput) {
    if (!selectedZone || !record) return;
    await getDNSAPI().updateRecord(selectedZone.id, record.id, input);
    toast.success(t("recordUpdated"));
    fetchRecords(selectedZone.id);
  }

  async function handleDeleteRecord() {
    if (!selectedZone || !record) return;
    await getDNSAPI().deleteRecord(selectedZone.id, record.id);
    toast.success(t("recordDeleted"));
    fetchRecords(selectedZone.id);
  }

  async function handleImport(bindData: string, expectedReplace: number | null) {
    if (!selectedZone) return;
    const records = await getDNSAPI().importZone(selectedZone.id, bindData, expectedReplace);
    fetchRecords(selectedZone.id);
    // Older panels can commit a replacement and return null or an empty list.
    if (!records?.length) throw new Error(t("importZeroRecords"));
    toast.success(t("importSuccess", { count: records.length }));
  }

  return (
    <>
      <RecordForm
        open={activeDialog === "add-record"}
        onOpenChange={(open) => !open && closeDialog()}
        onSubmit={handleCreateRecord}
      />

      <RecordForm
        open={activeDialog === "edit-record"}
        onOpenChange={(open) => !open && closeDialog()}
        record={record || null}
        onSubmit={handleUpdateRecord}
      />

      <DeleteDialog
        open={activeDialog === "delete-record"}
        onOpenChange={(open) => !open && closeDialog()}
        record={record || null}
        onConfirm={handleDeleteRecord}
      />

      {activeDialog === "import-zone" && selectedZone && (
        <ImportDialog
          key={selectedZone.id}
          open
          onOpenChange={(open) => !open && closeDialog()}
          zoneName={selectedZone.name}
          onPreview={(bindData) => getDNSAPI().previewImport(selectedZone.id, bindData)}
          onImport={handleImport}
        />
      )}

      <ExportDialog
        open={activeDialog === "export-zone"}
        onOpenChange={(open) => !open && closeDialog()}
      />
    </>
  );
}
