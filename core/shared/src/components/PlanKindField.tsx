import { useTranslation } from "react-i18next";
import { Label } from "@phpanel/ui/components/label";
import type { AccountKind } from "../lib/account-kind";

export function PlanKindField({ value, onChange, disabled }: {
  value: AccountKind;
  onChange: (kind: AccountKind) => void;
  disabled: boolean;
}) {
  const { t } = useTranslation();
  return (
    <fieldset disabled={disabled} className="space-y-2">
      <legend className="text-sm font-medium">{t("planForm.kind")}</legend>
      <div className="flex gap-4">
        {(["hosting", "static"] as const).map((kind) => (
          <Label key={kind} className="flex items-center gap-2">
            <input type="radio" name="kind" checked={kind === value} onChange={() => onChange(kind)} />
            {t(kind === "static" ? "nodeForm.nodeTypeStatic" : "nodeForm.nodeTypeHosting")}
          </Label>
        ))}
      </div>
    </fieldset>
  );
}
