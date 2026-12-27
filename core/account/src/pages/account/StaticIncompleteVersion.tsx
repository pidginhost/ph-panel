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
import { visibleText } from "../../lib/visible-text";

type Props = {
  version: string;
  /** How many files the version lacks, 0 when the server cannot name any. */
  count: number;
  /** Some of them, as the customer named them. */
  paths: string[];
  onAccept: () => void;
  onClose: () => void;
};

/** Asks again after the server refused a version that lacks files. */
export function StaticIncompleteVersion({ version, count, paths, onAccept, onClose }: Props) {
  const { t } = useTranslation();
  const more = count - paths.length;
  return (
    <AlertDialog open onOpenChange={(open) => !open && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{t("static.incompleteTitle")}</AlertDialogTitle>
          <AlertDialogDescription className="min-w-0 break-words">
            {t("static.incompleteText", { version })}
          </AlertDialogDescription>
        </AlertDialogHeader>
        {count > 0 && <p className="text-sm font-medium">{t("static.incompleteFiles", { count })}</p>}
        {paths.length > 0 && (
          <div
            role="region"
            aria-label={t("static.incompleteList")}
            tabIndex={0}
            className="max-h-[40vh] min-w-0 overflow-y-auto rounded-md border p-3 text-sm"
          >
            <ul className="space-y-1">
              {paths.map((path, i) => (
                <li key={i}>
                  <code dir="ltr" className="whitespace-pre-wrap break-all">
                    {visibleText(path)}
                  </code>
                </li>
              ))}
              {more > 0 && <li className="text-muted-foreground">{t("static.incompleteMore", { total: more })}</li>}
            </ul>
          </div>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
          <AlertDialogAction onClick={onAccept}>{t("static.activateAnyway")}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
