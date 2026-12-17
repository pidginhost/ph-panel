import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@phpanel/ui/components/button";
import { FolderOpen } from "lucide-react";
import { launchAppWindow } from "../../lib/launch-app";

export function FilesPage() {
  const { t } = useTranslation();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function launch() {
    setError("");
    setBusy(true);
    const result = await launchAppWindow("file-manager");
    setBusy(false);
    if (!result.ok) {
      setError(t(result.reason === "popup_blocked" ? "apps.popupBlocked" : result.reason === "no_url" ? "apps.noUrl" : "apps.launchFailed"));
    }
  }
  return (
    <div className="space-y-4">
      <h2 className="text-2xl font-bold">{t("nav.files")}</h2>
      <Button disabled={busy} onClick={launch}><FolderOpen />{t("simple.manageFiles")}</Button>
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
    </div>
  );
}
