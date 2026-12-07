import { isDesktop } from "../../lib/runtime";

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
        PH Panel Database Manager
      </span>
    </div>
  );
}
