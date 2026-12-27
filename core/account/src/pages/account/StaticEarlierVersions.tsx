import { useEffect, useId, useRef, useState } from "react";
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
import { Button } from "@phpanel/ui/components/button";
import { Label } from "@phpanel/ui/components/label";
import { Switch } from "@phpanel/ui/components/switch";
import { apiErrorCode, translateError } from "@phpanel/core-shared/lib/api/client";
import { formatBytes } from "@phpanel/core-shared/lib/format";
import { pollDelay } from "../../hooks/useNameservers";
import { staticSites, type EarlierVersions } from "../../lib/api/static-sites";

type Props = {
  /** Changes when the versions of the site did, and with them the numbers. */
  refresh: number;
  /** Runs when the server confirmed a choice, which may have deleted versions. */
  onConfirmed: () => void;
};

// Old numbers must not stand in the confirmation of a deletion.
const withoutNumbers = (known?: EarlierVersions) => known && { ...known, versions: null, bytes: null };

/** The choice to keep earlier versions. It is one for all sites of the account. */
export function StaticEarlierVersions({ refresh, onConfirmed }: Props) {
  const { t } = useTranslation();
  const id = useId();
  const [state, setState] = useState<EarlierVersions>();
  const [loadFailed, setLoadFailed] = useState(false);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const [asking, setAsking] = useState(false);
  const [look, setLook] = useState(0);
  const pending = useRef(false);

  // A change stops the reading, as an answer from before it would show the
  // old choice, and reads again once it ended, also after a lost answer.
  useEffect(() => {
    if (saving) return;
    let closed = false;
    let timer: ReturnType<typeof setTimeout>;
    let waits = 0;
    async function read() {
      try {
        const { data } = await staticSites.earlierVersions();
        if (closed) return;
        if (!data) throw new Error("empty answer");
        const confirmed = pending.current && !data.pending;
        pending.current = data.pending;
        setState(data);
        setLoadFailed(false);
        if (confirmed) onConfirmed();
      } catch {
        if (closed) return;
        setLoadFailed(true);
        setState(withoutNumbers);
      }
      // A server that is down can take days to confirm.
      if (pending.current) timer = setTimeout(() => void read(), pollDelay(waits++));
    }
    void read();
    return () => {
      closed = true;
      clearTimeout(timer);
    };
  }, [saving, look, refresh, onConfirmed]);

  async function save(change: typeof staticSites.keepEarlierVersions) {
    setAsking(false);
    setSaving(true);
    setError("");
    try {
      const { data } = await change();
      if (data) {
        pending.current = data.pending;
        setState(data);
      }
    } catch (e) {
      const code = apiErrorCode(e);
      setError(
        code === "node_unsupported"
          ? t("static.earlierUnsupported")
          : e instanceof Error
            ? e.message
            : translateError("static_site_update_failed"),
      );
    } finally {
      setSaving(false);
    }
  }

  if (!state) {
    return loadFailed ? (
      <div role="alert" className="border-t pt-4 text-sm">
        {t("static.earlierLoadFailed")}{" "}
        <Button variant="outline" size="sm" onClick={() => setLook((n) => n + 1)}>
          {t("common.retry")}
        </Button>
      </div>
    ) : null;
  }
  if (!state.available && !error) return null;

  const { enabled, versions } = state;
  const size = formatBytes(state.bytes);
  return (
    <section className="space-y-2 border-t pt-4 text-sm">
      {state.available && (
        <>
          <div className="flex items-center gap-2">
            <Switch
              id={id}
              aria-describedby={id + "-hint"}
              checked={enabled}
              disabled={saving}
              onCheckedChange={(keep) => {
                if (keep) return void save(staticSites.keepEarlierVersions);
                setAsking(true);
                setState(withoutNumbers);
                setLook((n) => n + 1);
              }}
            />
            <Label htmlFor={id}>{t("static.earlier")}</Label>
          </div>
          <div id={id + "-hint"} className="space-y-2 text-muted-foreground">
            <p>{t("static.earlierHint")}</p> <p>{t("static.earlierScope")}</p>
          </div>
          {versions ? (
            <p>{t("static.earlierUsage", { count: versions, size })}</p>
          ) : (
            enabled && <p>{versions === null ? t("static.earlierUnknown") : t("static.earlierNone")}</p>
          )}
          <div role="status">
            {/* The first choice of an account is off and unconfirmed too, with nothing to delete. */}
            {state.pending && <p>{!enabled && versions ? t("static.earlierDeleting") : t("static.earlierUnconfirmed")}</p>}
          </div>
          <AlertDialog open={asking} onOpenChange={setAsking}>
            <AlertDialogContent>
              <AlertDialogHeader>
                <AlertDialogTitle>{t("static.earlierOffTitle")}</AlertDialogTitle>
                <AlertDialogDescription className="font-medium text-foreground">
                  {versions === null
                    ? t("static.earlierOffUnknown")
                    : versions
                      ? t("static.earlierOffCount", { count: versions, size })
                      : t("static.earlierOffNone")}
                </AlertDialogDescription>
                <p className="text-sm text-muted-foreground">{t("static.earlierOffScope")}</p>
              </AlertDialogHeader>
              <AlertDialogFooter>
                <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
                <AlertDialogAction variant="destructive" onClick={() => void save(staticSites.deleteEarlierVersions)}>
                  {t("static.earlierOffDelete")}
                </AlertDialogAction>
              </AlertDialogFooter>
            </AlertDialogContent>
          </AlertDialog>
        </>
      )}
      {error && (
        <p role="alert" className="text-destructive">
          {error}
        </p>
      )}
    </section>
  );
}
