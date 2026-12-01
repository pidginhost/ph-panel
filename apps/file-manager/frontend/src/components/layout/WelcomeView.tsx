import { useTranslation } from "react-i18next";
import { HardDrive, Server, Globe } from "lucide-react";

export function WelcomeView() {
  const { t } = useTranslation();

  return (
    <div className="flex flex-col items-center justify-center h-full text-muted-foreground">
      <div className="flex items-center gap-4 mb-6">
        <HardDrive className="h-10 w-10 opacity-30" />
        <Server className="h-10 w-10 opacity-30" />
        <Globe className="h-10 w-10 opacity-30" />
      </div>
      <h2 className="text-lg font-medium text-foreground mb-2">
        {t("noActiveConnection")}
      </h2>
      <p className="text-sm text-center max-w-sm">
        {t("addConnectionToGetStarted")}
      </p>
    </div>
  );
}
