import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { useFileOperations } from "../../hooks/useFileOperations";

interface RenameDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  filePath: string;
  currentName: string;
}

export function RenameDialog({
  open,
  onOpenChange,
  filePath,
  currentName,
}: RenameDialogProps) {
  const { t } = useTranslation();
  const [name, setName] = useState(currentName);
  const { rename } = useFileOperations();

  useEffect(() => {
    setName(currentName);
  }, [currentName]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!name.trim() || name === currentName) return;
    await rename(filePath, name.trim());
    onOpenChange(false);
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <form onSubmit={handleSubmit}>
          <DialogHeader>
            <DialogTitle>{t("rename")}</DialogTitle>
          </DialogHeader>
          <div className="py-4">
            <Label htmlFor="rename">{t("newName")}</Label>
            <Input
              id="rename"
              value={name}
              onChange={(e) => setName(e.target.value)}
              autoFocus
              className="mt-1.5"
              onFocus={(e) => {
                // Select name without extension
                const dot = name.lastIndexOf(".");
                if (dot > 0) {
                  e.target.setSelectionRange(0, dot);
                } else {
                  e.target.select();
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
            <Button
              type="submit"
              disabled={!name.trim() || name === currentName}
            >
              {t("rename")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
