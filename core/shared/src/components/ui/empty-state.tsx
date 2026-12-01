import { ReactNode } from "react";
import { type LucideIcon } from "lucide-react";

interface EmptyStateProps {
  icon?: LucideIcon;
  title: string;
  description?: string;
  action?: ReactNode;
}

/**
 * Empty state for tables and lists. Shown when a list has zero items.
 * The icon stays muted; the title is the loud part. Optional action
 * (typically a "Create X" button) is rendered below the description.
 *
 * Usage:
 *   <EmptyState
 *     icon={Globe}
 *     title="No domains yet"
 *     description="Add a domain to start serving traffic"
 *     action={<Button>Add domain</Button>}
 *   />
 */
export function EmptyState({ icon: Icon, title, description, action }: EmptyStateProps) {
  return (
    <div className="flex flex-col items-center justify-center text-center py-12 px-4 border border-dashed rounded-lg">
      {Icon ? (
        <div className="h-12 w-12 rounded-full bg-muted flex items-center justify-center mb-3">
          <Icon className="h-6 w-6 text-muted-foreground" />
        </div>
      ) : null}
      <h3 className="text-base font-medium">{title}</h3>
      {description ? (
        <p className="text-sm text-muted-foreground mt-1 max-w-sm">{description}</p>
      ) : null}
      {action ? <div className="mt-4">{action}</div> : null}
    </div>
  );
}
