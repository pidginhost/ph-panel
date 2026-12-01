import { useEffect, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { useTranslation } from "react-i18next";
import { impersonationHandoff } from "@phpanel/core-shared/lib/api/auth";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { ShieldAlert } from "lucide-react";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";

// ImpersonateHandoffPage is the landing route the admin/account SPA
// redirects to with a one-time handoff code. It exchanges the code for
// the impersonated tenant session, stores it, and drops the operator on
// the tenant dashboard. Lives outside the auth guard because the
// operator is not yet authenticated on this origin when they arrive.
export function ImpersonateHandoffPage() {
  const { t } = useTranslation();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const acceptImpersonation = useAuthStore((s) => s.acceptImpersonation);
  const [failed, setFailed] = useState(false);
  // The handoff code is single-use; React StrictMode double-invokes
  // effects in dev, which would consume it twice and fail the second
  // time. Guard so we exchange exactly once.
  const exchanged = useRef(false);

  useEffect(() => {
    if (exchanged.current) return;
    exchanged.current = true;

    const code = params.get("code");
    if (!code) {
      setFailed(true);
      return;
    }
    impersonationHandoff(code)
      .then((resp) => {
        if (!resp.data) {
          setFailed(true);
          return;
        }
        acceptImpersonation(
          resp.data.user,
          resp.data.access_token,
          resp.data.refresh_token,
          resp.data.return_url,
        );
        navigate("/", { replace: true });
      })
      .catch(() => setFailed(true));
  }, [params, acceptImpersonation, navigate]);

  if (failed) {
    return (
      <div className="min-h-screen flex items-center justify-center bg-background p-6">
        <Card className="max-w-md w-full">
          <CardHeader>
            <div className="flex items-center gap-2">
              <ShieldAlert className="h-5 w-5 text-amber-500" />
              <CardTitle>{t("impersonate.handoffFailedTitle")}</CardTitle>
            </div>
          </CardHeader>
          <CardContent className="space-y-4">
            <p className="text-sm text-muted-foreground">
              {t("impersonate.handoffFailedBody")}
            </p>
            <Button className="w-full" onClick={() => navigate("/login", { replace: true })}>
              {t("impersonate.backToSignIn")}
            </Button>
          </CardContent>
        </Card>
      </div>
    );
  }

  return (
    <div className="min-h-screen flex items-center justify-center bg-background">
      <PageLoader label={t("impersonate.handingOff")} />
    </div>
  );
}
