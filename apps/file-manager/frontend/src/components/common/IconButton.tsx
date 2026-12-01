import { Button } from "@phpanel/ui/components/button";
import {
  Tooltip,
  TooltipTrigger,
  TooltipContent,
} from "@phpanel/ui/components/tooltip";
import type { LucideIcon } from "lucide-react";

interface IconButtonProps {
  icon: LucideIcon;
  tooltip: string;
  onClick?: () => void;
  disabled?: boolean;
  active?: boolean;
  variant?: "ghost" | "secondary" | "outline";
  size?: "sm" | "default";
  className?: string;
}

export function IconButton({
  icon: Icon,
  tooltip,
  onClick,
  disabled,
  active,
  variant = "ghost",
  size = "sm",
  className,
}: IconButtonProps) {
  const sizeClass = size === "sm" ? "h-7 w-7" : "h-8 w-8";
  const iconSize = size === "sm" ? "h-4 w-4" : "h-4.5 w-4.5";

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          variant={active ? "secondary" : variant}
          size="icon"
          className={`${sizeClass} ${className ?? ""}`}
          onClick={onClick}
          disabled={disabled}
        >
          <Icon className={iconSize} />
        </Button>
      </TooltipTrigger>
      <TooltipContent side="bottom">
        <p>{tooltip}</p>
      </TooltipContent>
    </Tooltip>
  );
}
