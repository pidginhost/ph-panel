import { useState } from "react";
import { useTranslation } from "react-i18next";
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
import { ScrollArea } from "@phpanel/ui/components/scroll-area";
import { useFileOperations } from "../../hooks/useFileOperations";

interface DeleteDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  paths: string[];
}

export function DeleteDialog({ open, onOpenChange, paths }: DeleteDialogProps) {
  const { t } = useTranslation();
  const [submitting, setSubmitting] = useState(false);
  const { deleteFiles } = useFileOperations();

  async function handleDelete() {
    setSubmitting(true);
    await deleteFiles(paths);
    setSubmitting(false);
  }

  const names = paths.map((p) => p.split("/").pop()!);

  return (
    <AlertDialog open={open} onOpenChange={onOpenChange}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>
            {t("deleteItemTitle", { count: paths.length })}
          </AlertDialogTitle>
          <AlertDialogDescription>
            {t("thisActionCannotBeUndone")}
          </AlertDialogDescription>
        </AlertDialogHeader>
        {names.length > 0 && (
          <ScrollArea className="max-h-32">
            <ul className="text-sm text-muted-foreground space-y-0.5 px-1">
              {names.map((name, i) => (
                <li key={i} className="truncate">
                  {name}
                </li>
              ))}
            </ul>
          </ScrollArea>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel>{t("cancel")}</AlertDialogCancel>
          <AlertDialogAction
            onClick={handleDelete}
            disabled={submitting}
            className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
          >
            {submitting ? t("deleting") : t("delete")}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
