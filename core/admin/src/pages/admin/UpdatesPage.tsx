import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { updates as updatesApi, type UpdatesResponse, type MirrorVersion } from "../../lib/api/admin";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Button } from "@phpanel/ui/components/button";
import { Badge } from "@phpanel/ui/components/badge";
import { Label } from "@phpanel/ui/components/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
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
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { NO_VALUE, formatDate, formatDateTime } from "@phpanel/core-shared/lib/format";

// UpdatesPage renders the panel-side deploy console for the agent
// fleet: which versions the mirror has, what the panel's pinning
// the fleet to right now, and which nodes have converged.
//
// Promote action: writes agent.update.target_version + .channel via
// the existing system_settings PUT endpoint. The FleetConfigService
// picks them up and pushes via SetFleetConfig within seconds; each
// agent's update reconciler converges within an hour (default
// tick) of the push.
export function UpdatesPage() {
  const { t } = useTranslation();
  const [data, setData] = useState<UpdatesResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  // Empty until the first load reports the saved channel. After the
  // operator picks one, their choice sticks for the session.
  const [channel, setChannel] = useState("");
  const [promoteTarget, setPromoteTarget] = useState<MirrorVersion | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const latestRequest = useRef(0);

  function refresh(ch = channel) {
    // A slow answer for a channel the operator already left must not win.
    const seq = ++latestRequest.current;
    if (!data) setLoading(true);
    updatesApi.get(ch || undefined).then((r) => {
      if (seq !== latestRequest.current) return;
      const d = r.data as UpdatesResponse;
      setData(d);
      setError("");
      if (!ch && d?.channel) setChannel(d.channel);
    }).catch((err) => {
      if (seq === latestRequest.current) setError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (seq === latestRequest.current) setLoading(false);
    });
  }

  useEffect(() => refresh(), []);

  function handleChannelChange(ch: string) {
    setChannel(ch);
    refresh(ch);
  }

  async function handlePromote() {
    if (!promoteTarget) return;
    setSubmitting(true);
    try {
      await updatesApi.pin(promoteTarget.version, channel);
      toast.success(t("updates.promoted", { version: promoteTarget.version }));
      setPromoteTarget(null);
      refresh();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("updates.promoteFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  async function handleClearPin() {
    if (!data) return;
    setSubmitting(true);
    try {
      // Clearing the pin keeps the saved channel, whatever the selector shows.
      await updatesApi.pin("", data.channel);
      toast.success(t("updates.pinCleared"));
      refresh();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("updates.clearPinFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  if (loading) return <PageLoader />;
  if (!data) {
    return (
      <div>
        <h2 className="text-2xl font-bold mb-4">{t("updates.title")}</h2>
        <ErrorBanner message={error} onRetry={() => refresh()} />
      </div>
    );
  }

  // Old agents on prior schemas may return null for these slices.
  // ?? [] makes the page render an empty table instead of crashing
  // on .length / .map of null.
  const apt = data.apt_available ?? [];
  const rpm = data.rpm_available ?? [];
  const aptVersions = new Set(apt.map((v) => v.version));
  const rpmVersions = new Set(rpm.map((v) => v.version));
  const available = [...apt, ...rpm.filter((v) => !aptVersions.has(v.version))];
  const nodeVersions = data.node_versions ?? [];
  // The channel the lists on screen were read from: the previous one until a newly picked channel answers.
  const listedChannel = data.listed_channel;
  // The API sends Go's zero time until the mirror has answered once.
  const fetchedAt = formatDateTime(data.last_fetched_at);
  const channelLabels: Record<string, string> = {
    stable: t("updates.channelName.stable"),
    beta: t("updates.channelName.beta"),
  };
  const channelLabel = (ch: string) => channelLabels[ch] ?? ch;
  const severityLabels: Record<string, string> = {
    regular: t("updates.severityRegular"),
    security: t("updates.severitySecurity"),
  };

  return (
    <div>
      <h2 className="text-2xl font-bold mb-1">{t("updates.title")}</h2>
      <p className="text-muted-foreground mb-6">{t("updates.subtitle")}</p>

      {error && <ErrorBanner message={error} onRetry={() => refresh()} />}

      <Card className="mb-6">
        <CardHeader>
          <CardTitle className="text-base">{t("updates.currentlyPinned")}</CardTitle>
          <CardDescription>
            {data.pinned_version
              ? t("updates.pinnedTo", { version: data.pinned_version, channel: channelLabel(data.channel) })
              : t("updates.noPin")}
            <span className="block text-xs mt-1">
              {fetchedAt === NO_VALUE ? t("updates.neverFetched") : t("updates.lastFetched", { at: fetchedAt })}
            </span>
          </CardDescription>
        </CardHeader>
        <CardContent>
          <div className="flex items-center gap-3">
            <Label htmlFor="updateChannel" className="text-sm font-normal text-muted-foreground">{t("updates.channel")}</Label>
            <Select value={channel} onValueChange={handleChannelChange}>
              <SelectTrigger id="updateChannel" className="w-32">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {Object.entries(channelLabels).map(([value, label]) => (
                  <SelectItem key={value} value={value}>{label}</SelectItem>
                ))}
              </SelectContent>
            </Select>
            {data.pinned_version && (
              <Button variant="outline" size="sm" onClick={handleClearPin} disabled={submitting}>
                {t("updates.clearPin")}
              </Button>
            )}
          </div>
          <p className="mt-2 text-xs text-muted-foreground">{t("updates.channelHint")}</p>
        </CardContent>
      </Card>

      <Card className="mb-6">
        <CardHeader>
          <CardTitle className="text-base">{t("updates.availableVersions")}</CardTitle>
          <CardDescription>{t("updates.versionsForChannel", { channel: channelLabel(listedChannel) })}</CardDescription>
        </CardHeader>
        <CardContent>
          {available.length === 0 ? (
            <div className="text-sm text-muted-foreground">{t("updates.noVersions")}</div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("updates.version")}</TableHead>
                  <TableHead>{t("updates.released")}</TableHead>
                  <TableHead>{t("updates.severity")}</TableHead>
                  <TableHead>{t("updates.packages")}</TableHead>
                  <TableHead className="text-right">{t("common.actions")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {available.map((v) => (
                  <TableRow key={v.version}>
                    <TableCell className="font-mono">{v.version}</TableCell>
                    <TableCell className="text-muted-foreground">
                      {formatDate(v.released_at)}
                    </TableCell>
                    <TableCell>
                      {v.severity === "security"
                        ? <Badge variant="destructive">{severityLabels[v.severity]}</Badge>
                        : <span className="text-muted-foreground">{severityLabels[v.severity] ?? v.severity}</span>}
                    </TableCell>
                    <TableCell>
                      <div className="flex gap-1">
                        {aptVersions.has(v.version) && <Badge variant="outline">apt</Badge>}
                        {rpmVersions.has(v.version) && <Badge variant="outline">rpm</Badge>}
                      </div>
                    </TableCell>
                    <TableCell className="text-right">
                      {v.version === data.pinned_version ? (
                        <Badge variant="secondary">{t("updates.currentPin")}</Badge>
                      ) : (
                        <Button size="sm" onClick={() => setPromoteTarget(v)} disabled={submitting || listedChannel !== channel}>
                          {t("updates.promote")}
                        </Button>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("updates.nodeStatus")}</CardTitle>
          <CardDescription>{t("updates.nodeStatusDesc")}</CardDescription>
        </CardHeader>
        <CardContent>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("updates.node")}</TableHead>
                <TableHead>{t("updates.runningVersion")}</TableHead>
                <TableHead>{t("updates.matchesPin")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {nodeVersions.length === 0 && (
                <TableRow>
                  <TableCell colSpan={3} className="text-muted-foreground">{t("updates.noNodes")}</TableCell>
                </TableRow>
              )}
              {nodeVersions.map((n) => {
                return (
                  <TableRow key={n.node_id}>
                    <TableCell>{n.node_name}</TableCell>
                    <TableCell className="font-mono">
                      {n.running_version || <span className="text-muted-foreground">{t("updates.unknown")}</span>}
                    </TableCell>
                    <TableCell>
                      {!data.pinned_version
                        ? <span className="text-muted-foreground">{NO_VALUE}</span>
                        : n.running_version === data.pinned_version
                          ? <Badge variant="default">{t("updates.upToDate")}</Badge>
                          : <Badge variant="destructive">{t("updates.lagging")}</Badge>}
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      <AlertDialog open={!!promoteTarget} onOpenChange={(open) => !open && !submitting && setPromoteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("updates.promoteTitle", { version: promoteTarget?.version })}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("updates.promoteDescription", { version: promoteTarget?.version, channel: channelLabel(channel) })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={submitting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              onClick={(e) => {
                // Stay open with the pending label until the save settles.
                e.preventDefault();
                void handlePromote();
              }}
              disabled={submitting}
            >
              {submitting ? t("common.saving") : t("updates.promote")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
