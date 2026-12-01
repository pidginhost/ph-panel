import { forwardRef } from "react";
import { Button } from "@phpanel/ui/components/button";
import {
  Tooltip,
  TooltipTrigger,
  TooltipContent,
} from "@phpanel/ui/components/tooltip";

interface IconButtonProps
  extends React.ComponentPropsWithoutRef<typeof Button> {
  tooltip: string;
}

export const IconButton = forwardRef<HTMLButtonElement, IconButtonProps>(
  function IconButton({ tooltip, children, ...props }, ref) {
    // Forward the tooltip text as the button's accessible name. The
    // visual <TooltipContent> only fires on hover/focus and is not
    // exposed to assistive tech; without aria-label every icon-only
    // action shows up as an unnamed button for screen-reader users.
    return (
      <Tooltip>
        <TooltipTrigger asChild>
          <Button
            ref={ref}
            variant="ghost"
            size="icon-xs"
            aria-label={tooltip}
            {...props}
          >
            {children}
          </Button>
        </TooltipTrigger>
        <TooltipContent>{tooltip}</TooltipContent>
      </Tooltip>
    );
  },
);
