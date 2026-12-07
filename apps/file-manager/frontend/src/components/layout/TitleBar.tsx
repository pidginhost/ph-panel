import { isDesktop } from "../../lib/runtime";

/**
 * macOS-style draggable title bar region.
 * When using TitleBarHiddenInset in Wails, the native title bar is hidden
 * but the traffic light buttons (close/minimize/zoom) are inset at ~(12, 12).
 * The traffic lights are roughly 54px wide and 16px tall, positioned about
 * 12px from the top. We need enough height to clear them.
 */
export function TitleBar() {
  if (!isDesktop) return null;

  return (
    <div
      className="h-10 shrink-0 flex items-end justify-center pb-1 select-none"
      style={
        {
          WebkitAppRegion: "drag",
          "--wails-draggable": "drag",
        } as React.CSSProperties
      }
    >
      <span className="text-xs text-muted-foreground font-medium">
        PH Panel File Manager
      </span>
    </div>
  );
}
