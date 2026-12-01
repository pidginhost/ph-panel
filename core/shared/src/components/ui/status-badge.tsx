import { useTranslation } from "react-i18next";
import type { LucideIcon } from "lucide-react";
import { Badge } from "@phpanel/ui/components/badge";
import i18n from "../../i18n";
import { NO_VALUE } from "../../lib/format";

type Variant = "default" | "secondary" | "destructive" | "warning" | "outline";

// One colour per state on every page: done or healthy is default, in progress
// is secondary, broken or blocked is destructive, needs attention is warning,
// waiting or off is outline.
const VARIANTS: Record<string, Variant> = {
  active: "default",
  success: "default",
  completed: "default",
  sent: "default",
  healthy: "default",
  running: "secondary",
  provisioning: "secondary",
  started: "secondary",
  resolved: "secondary",
  configuring: "secondary",
  warning: "warning",
  degraded: "warning",
  suspended: "destructive",
  failed: "destructive",
  error: "destructive",
  dead: "destructive",
  firing: "destructive",
};

/** Badge colour for a status value. Unknown and waiting states are outline. */
export function statusVariant(status: string): Variant {
  return VARIANTS[status] ?? "outline";
}

/** Translated name of a status value. Also fits DataTable's facet formatValue. */
export function statusLabel(status: string): string {
  if (!status) return NO_VALUE;
  const key = `status.${status}`;
  if (i18n.exists(key)) return i18n.t(key);
  // A status this build does not know: "pending_review" reads as "Pending review".
  const words = status.replace(/_/g, " ");
  return words.charAt(0).toUpperCase() + words.slice(1);
}

interface StatusBadgeProps {
  status: string;
  /** Page-specific wording. The colour still comes from the status. */
  label?: string;
  /** Drawn before the wording, hidden from screen readers. */
  icon?: LucideIcon;
  className?: string;
}

/** StatusBadge shows a status value with the same colour and wording on every page. */
export function StatusBadge({ status, label, icon: Icon, className }: StatusBadgeProps) {
  // Subscribes the badge to language changes; statusLabel reads the same instance.
  useTranslation();
  return (
    <Badge variant={statusVariant(status)} className={className}>
      {Icon && <Icon aria-hidden />}
      {label ?? statusLabel(status)}
    </Badge>
  );
}
