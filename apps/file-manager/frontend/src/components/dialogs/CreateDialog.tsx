import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
  DialogDescription,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { useFileStore } from "../../stores/file.store";
import { useFileOperations } from "../../hooks/useFileOperations";

interface CreateDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  type: "file" | "folder";
}

export function CreateDialog({ open, onOpenChange, type }: CreateDialogProps) {
  const { t } = useTranslation();
  const [name, setName] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const { createFile, createDirectory } = useFileOperations();
  const currentPath = useFileStore((s) => s.currentPath);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!name.trim()) return;
    setSubmitting(true);
    if (type === "file") {
      await createFile(name.trim());
    } else {
      await createDirectory(name.trim());
    }
    setName("");
    setSubmitting(false);
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <form onSubmit={handleSubmit}>
          <DialogHeader>
            <DialogTitle>
              {type === "file" ? t("newFileTitle") : t("newFolderTitle")}
            </DialogTitle>
            <DialogDescription>
              {t("createIn", { path: currentPath })}
            </DialogDescription>
          </DialogHeader>
          <div className="py-4">
            <Label htmlFor="name">{t("name")}</Label>
            <Input
              id="name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={type === "file" ? "untitled.txt" : "new-folder"}
              autoFocus
              className="mt-1.5"
              onFocus={(e) => {
                if (type === "file") {
                  const dot = name.lastIndexOf(".");
                  if (dot > 0) e.target.setSelectionRange(0, dot);
                }
              }}
            />
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => onOpenChange(false)}
            >
              {t("cancel")}
            </Button>
            <Button type="submit" disabled={!name.trim() || submitting}>
              {submitting ? t("creating") : t("create")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
