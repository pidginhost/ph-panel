import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { Textarea } from "@phpanel/ui/components/textarea";
import { mailSettings, type MailSpamPolicy, type SpamFilterMode } from "../../lib/api/account";
import { splitSpamSenderList } from "../../lib/mail-spam-policy";

// SpamPolicyForm edits the account-wide inbound spam policy that applies to
// every mailbox of the account.
export function SpamPolicyForm() {
  const { t } = useTranslation();
  const [mode, setMode] = useState<SpamFilterMode>("standard");
  const [subjectPrefix, setSubjectPrefix] = useState("[SPAM]");
  const [allowlist, setAllowlist] = useState("");
  const [blocklist, setBlocklist] = useState("");
  const [scoreThreshold, setScoreThreshold] = useState("0");
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");

  function apply(policy: MailSpamPolicy) {
    setMode(policy.spam_filter_mode);
    setSubjectPrefix(policy.spam_subject_prefix || "[SPAM]");
    setAllowlist((policy.spam_allowlist || []).join("\n"));
    setBlocklist((policy.spam_blocklist || []).join("\n"));
    setScoreThreshold(String(policy.spam_score_threshold ?? 0));
  }

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const response = await mailSettings.getSpamPolicy();
      if (!response.data) throw new Error("mail spam policy response is empty");
      apply(response.data);
      setLoaded(true);
    } catch {
      setLoaded(false);
    } finally {
      setLoading(false);
    }
    // No dependency on t: a language switch must not refetch and replace an unsaved draft.
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  async function save(event: React.FormEvent) {
    event.preventDefault();
    setError("");
    setSubmitting(true);
    try {
      const res = await mailSettings.updateSpamPolicy({
        spam_filter_mode: mode,
        spam_subject_prefix: subjectPrefix,
        spam_allowlist: splitSpamSenderList(allowlist),
        spam_blocklist: splitSpamSenderList(blocklist),
        spam_score_threshold: Number(scoreThreshold) || 0,
      });
      if (res.data) apply(res.data);
      toast.success(t("emailPage.spamSaved"));
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : t("emailPage.spamSaveFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Card className="max-w-3xl">
      <CardHeader>
        <CardTitle className="text-base">{t("emailPage.spamTitle")}</CardTitle>
        <CardDescription>{t("emailPage.spamDescription")}</CardDescription>
      </CardHeader>
      <CardContent>
        {loading && <PageLoader />}
        {/* Without the stored policy the fields would hold defaults, and saving would replace it. */}
        {!loading && !loaded && <ErrorBanner message={t("emailPage.spamLoadFailed")} onRetry={() => void load()} />}
        {loaded && error && <ErrorBanner message={error} />}
        {loaded && <form onSubmit={(event) => void save(event)} className="space-y-4">
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div className="space-y-1.5">
              <Label htmlFor="spamFilterMode">{t("emailPage.spamMode")}</Label>
              <Select value={mode} onValueChange={(value) => setMode(value as SpamFilterMode)}>
                <SelectTrigger id="spamFilterMode">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="standard">{t("emailPage.spamModeStandard")}</SelectItem>
                  <SelectItem value="strict">{t("emailPage.spamModeStrict")}</SelectItem>
                  <SelectItem value="relaxed">{t("emailPage.spamModeRelaxed")}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="spamSubjectPrefix">{t("emailPage.spamSubjectPrefix")}</Label>
              <Input
                id="spamSubjectPrefix"
                value={subjectPrefix}
                maxLength={32}
                aria-describedby="spamSubjectPrefixHint"
                onChange={(event) => setSubjectPrefix(event.target.value)}
              />
              <p id="spamSubjectPrefixHint" className="text-xs text-muted-foreground">{t("emailPage.spamSubjectPrefixHint")}</p>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="spamScoreThreshold">{t("emailPage.spamScore")}</Label>
              <Input
                id="spamScoreThreshold"
                type="number"
                min={0}
                max={1000}
                step="any"
                value={scoreThreshold}
                aria-describedby="spamScoreThresholdHint"
                onChange={(event) => setScoreThreshold(event.target.value)}
              />
              <p id="spamScoreThresholdHint" className="text-xs text-muted-foreground">{t("emailPage.spamScoreHint")}</p>
            </div>
          </div>
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div className="space-y-1.5">
              <Label htmlFor="spamAllowlist">{t("emailPage.spamAllowlist")}</Label>
              <Textarea
                id="spamAllowlist"
                rows={4}
                placeholder={t("emailPage.spamAllowlistPlaceholder")}
                value={allowlist}
                onChange={(event) => setAllowlist(event.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="spamBlocklist">{t("emailPage.spamBlocklist")}</Label>
              <Textarea
                id="spamBlocklist"
                rows={4}
                placeholder={t("emailPage.spamBlocklistPlaceholder")}
                value={blocklist}
                onChange={(event) => setBlocklist(event.target.value)}
              />
            </div>
          </div>
          <Button type="submit" disabled={submitting} size="sm">
            {submitting ? t("common.saving") : t("emailPage.spamSave")}
          </Button>
        </form>}
      </CardContent>
    </Card>
  );
}
