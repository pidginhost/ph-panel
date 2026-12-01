import { useTranslation } from "react-i18next";
import { WebhooksPanel } from "@phpanel/core-shared/components/WebhooksPanel";
import { webhooks } from "../../lib/api/account";

export function WebhooksPage() {
  const { t } = useTranslation();
  return <WebhooksPanel title={t("nav.webhooks")} api={webhooks} />;
}
