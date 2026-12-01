import type { TFunction } from "i18next";
import { toast } from "sonner";
import { launchAppWindow } from "../../lib/launch-app";

// openWebmail opens webmail in its own tab. A launch that fails closes the
// tab again, so every failure is said in a toast.
export async function openWebmail(t: TFunction): Promise<void> {
  const result = await launchAppWindow("webmail");
  if (result.ok) return;
  if (result.reason === "popup_blocked") {
    toast.error(t("apps.popupBlocked"));
  } else if (result.reason === "no_url") {
    toast.error(t("apps.noUrl"));
  } else {
    toast.error(result.error instanceof Error && result.error.message ? result.error.message : t("apps.launchFailed"));
  }
}
