import { useTranslation } from "react-i18next";
import { Globe } from "lucide-react";

export function WelcomeView() {
  const { t } = useTranslation();

  return (
    <div className="flex flex-col items-center justify-center h-full gap-4 text-muted-foreground">
      <Globe className="h-16 w-16 opacity-20" />
      <div className="text-center">
        <h2 className="text-lg font-medium mb-1">{t("welcomeTitle")}</h2>
        <p className="text-sm">{t("welcomeDescription")}</p>
      </div>
    </div>
  );
}
