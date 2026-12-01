import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Label } from "@phpanel/ui/components/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";

export interface TargetOption {
  id: string;
  name: string;
}

export interface CpanelTarget {
  node_id?: string;
  plan_id?: string;
  reseller_id?: string;
  auto_apply: boolean;
}

export interface TargetStepProps {
  nodes: TargetOption[];
  plans: TargetOption[];
  /** owners is supplied by the owner panel only. The reseller panel omits it,
   *  matching the server rule that a reseller's job is forced to the caller:
   *  a disabled control would imply the field exists and is unavailable, when
   *  in truth the reseller has no say in it at all. */
  owners?: TargetOption[];
  /** planRequired is set by the reseller panel: the server refuses a
   *  reseller's job that names no plan. */
  planRequired?: boolean;
  /** busy locks the step while the job is being created. */
  busy?: boolean;
  onSelected: (target: CpanelTarget) => void;
  onBack?: () => void;
}

/** AUTO is the sentinel for "let the panel decide". Radix Select has no empty
 *  value, so an explicit choice stands in for one. */
const AUTO = "auto";

export function TargetStep({ nodes, plans, owners, planRequired, busy, onSelected, onBack }: TargetStepProps) {
  const { t } = useTranslation();
  const [nodeID, setNodeID] = useState(AUTO);
  // Empty shows the placeholder: a required plan has no default.
  const [planID, setPlanID] = useState(planRequired ? "" : AUTO);
  const [ownerID, setOwnerID] = useState(AUTO);
  const [autoApply, setAutoApply] = useState(false);

  function selection(): CpanelTarget {
    const target: CpanelTarget = { auto_apply: autoApply };
    if (nodeID !== AUTO) target.node_id = nodeID;
    if (planID !== AUTO && planID !== "") target.plan_id = planID;
    if (owners && ownerID !== AUTO) target.reseller_id = ownerID;
    return target;
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("cpanelMigrations.destination")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="grid gap-4 sm:grid-cols-2">
          {nodes.length > 0 ? (
            <Picker
              id="cpanel-node"
              label={t("cpanelMigrations.node")}
              value={nodeID}
              options={nodes}
              autoLabel={t("cpanelMigrations.placeAuto")}
              onChange={setNodeID}
            />
          ) : null}
          {planRequired && plans.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("cpanelMigrations.noPlans")}</p>
          ) : (
            <Picker
              id="cpanel-plan"
              label={t("cpanelMigrations.plan")}
              value={planID}
              options={plans}
              autoLabel={planRequired ? undefined : t("cpanelMigrations.noPlan")}
              placeholder={t("cpanelMigrations.choosePlan")}
              onChange={setPlanID}
            />
          )}
          {owners ? (
            <Picker
              id="cpanel-owner"
              label={t("cpanelMigrations.owner")}
              value={ownerID}
              options={owners}
              autoLabel={t("cpanelMigrations.ownerMe")}
              onChange={setOwnerID}
            />
          ) : null}
        </div>

        <div className="flex items-start gap-2">
          <Checkbox
            id="cpanel-auto-apply"
            checked={autoApply}
            onCheckedChange={(v) => setAutoApply(v === true)}
          />
          <div className="space-y-1">
            <Label htmlFor="cpanel-auto-apply">{t("cpanelMigrations.autoApply")}</Label>
            <p className="text-xs text-muted-foreground">
              {t("cpanelMigrations.autoApplyHelp")}
            </p>
          </div>
        </div>

        <div className="flex gap-2">
          {onBack ? (
            <Button variant="outline" onClick={onBack} disabled={busy}>
              {t("cpanelMigrations.back")}
            </Button>
          ) : null}
          <Button onClick={() => onSelected(selection())} disabled={busy || planID === ""}>
            {t("cpanelMigrations.continue")}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

function Picker({
  id,
  label,
  value,
  options,
  autoLabel,
  placeholder,
  onChange,
}: {
  id: string;
  label: string;
  value: string;
  options: TargetOption[];
  /** Absent when the choice cannot be left to the panel. */
  autoLabel?: string;
  placeholder?: string;
  onChange: (value: string) => void;
}) {
  return (
    <div className="space-y-2">
      <Label htmlFor={id}>{label}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} aria-label={label}>
          <SelectValue placeholder={placeholder} />
        </SelectTrigger>
        <SelectContent>
          {autoLabel ? <SelectItem value={AUTO}>{autoLabel}</SelectItem> : null}
          {options.map((option) => (
            <SelectItem key={option.id} value={option.id}>
              {option.name}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}
