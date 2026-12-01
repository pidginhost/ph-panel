import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Pencil, Trash2 } from "lucide-react";
import type { EmailForwarder } from "@phpanel/core-shared/lib/types";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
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
import { Badge } from "@phpanel/ui/components/badge";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { emailForwarders as emailForwardersApi } from "../../lib/api/account";
import { ForwarderDialog } from "./ForwarderDialog";

interface ForwarderTableProps {
  forwarders: EmailForwarder[];
  emptyMessage: string;
  onChanged: () => void;
}

export function ForwarderTable({ forwarders, emptyMessage, onChanged }: ForwarderTableProps) {
  const { t } = useTranslation();
  // Each target outlives its open flag so the dialog still names the
  // forwarder while it animates out.
  const [deleteTarget, setDeleteTarget] = useState<EmailForwarder | null>(null);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [editTarget, setEditTarget] = useState<EmailForwarder | null>(null);
  const [editOpen, setEditOpen] = useState(false);

  // The confirmation stays open until the server has answered, and after a
  // failure, so the delete can be tried again from it.
  async function confirmDelete() {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    try {
      await emailForwardersApi.delete(deleteTarget.id);
      toast.success(t("emailPage.deletedSuccessfully"));
      setDeleteOpen(false);
      onChanged();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  }

  return (
    <>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{t("emailPage.source")}</TableHead>
            <TableHead>{t("emailPage.destination")}</TableHead>
            <TableHead className="w-24 text-right"><span className="sr-only">{t("emailPage.actions")}</span></TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {forwarders.map((forwarder) => (
            <TableRow key={forwarder.id}>
              <TableCell className="font-medium">
                {forwarder.source}
                {/* The API stores a catch-all as "@domain", with no local part. */}
                {forwarder.source.startsWith("@") && (
                  <Badge variant="secondary" className="ml-2">{t("emailPage.catchAll")}</Badge>
                )}
              </TableCell>
              <TableCell>{forwarder.destination}</TableCell>
              <TableCell className="text-right">
                <div className="flex justify-end gap-1">
                  <IconButton
                    tooltip={t("common.edit")}
                    aria-label={t("emailPage.editNamed", { label: forwarder.source })}
                    onClick={() => {
                      setEditTarget(forwarder);
                      setEditOpen(true);
                    }}
                  >
                    <Pencil className="h-3.5 w-3.5" />
                  </IconButton>
                  <IconButton
                    tooltip={t("common.delete")}
                    aria-label={t("emailPage.deleteNamed", { label: forwarder.source })}
                    onClick={() => {
                      setDeleteTarget(forwarder);
                      setDeleteOpen(true);
                    }}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </IconButton>
                </div>
              </TableCell>
            </TableRow>
          ))}
          {forwarders.length === 0 && (
            <TableRow>
              <TableCell colSpan={3} className="text-center text-muted-foreground">{emptyMessage}</TableCell>
            </TableRow>
          )}
        </TableBody>
      </Table>
      <ForwarderDialog
        open={editOpen}
        onOpenChange={setEditOpen}
        domains={[]}
        defaultDomainId=""
        forwarder={editTarget}
        onSaved={onChanged}
      />
      <AlertDialog open={deleteOpen} onOpenChange={(open) => !deleting && setDeleteOpen(open)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("emailPage.deleteTitle", { label: deleteTarget?.source ?? "" })}</AlertDialogTitle>
            <AlertDialogDescription>{t("emailPage.deleteDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(event) => {
                event.preventDefault();
                void confirmDelete();
              }}
            >
              {deleting ? t("emailPage.deleting") : t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}
