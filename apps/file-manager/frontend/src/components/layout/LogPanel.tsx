import { useState, useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { cn } from "@phpanel/ui";
import { Button } from "@phpanel/ui/components/button";
import {
  Tooltip,
  TooltipTrigger,
  TooltipContent,
} from "@phpanel/ui/components/tooltip";
import {
  ChevronDown,
  ChevronUp,
  Trash2,
  Maximize2,
  Minimize2,
} from "lucide-react";
import { callService, isDesktop, wails } from "../../lib/runtime";

interface LogEntry {
  time: string;
  level: string;
  message: string;
}

const levelColors: Record<string, string> = {
  info: "text-blue-400",
  error: "text-red-400",
  debug: "text-gray-400",
};

export function LogPanel() {
  const { t } = useTranslation();
  const [entries, setEntries] = useState<LogEntry[]>([]);
  const [open, setOpen] = useState(false);
  const [maximized, setMaximized] = useState(false);
  const [devMode, setDevMode] = useState(false);
  const bottomRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!isDesktop) return;

    // Check if dev mode is active
    callService<boolean>("LogService.IsDevMode").then((v) => {
      setDevMode(v);
      if (v) {
        callService<LogEntry[] | null>("LogService.GetEntries").then((e) =>
          setEntries(e || []),
        );
      }
    });

    // Listen for new log entries; the cleanup avoids double registration.
    let cancel: (() => void) | undefined;
    let unmounted = false;
    wails?.then(({ Events }) => {
      if (unmounted) return;
      cancel = Events.On("log:entry", ({ data: entry }: { data: LogEntry }) => {
        setEntries((prev) => {
          const next = [...prev, entry];
          return next.length > 1000 ? next.slice(-1000) : next;
        });
      });
    });
    return () => {
      unmounted = true;
      cancel?.();
    };
  }, []);

  // Auto-scroll to bottom
  useEffect(() => {
    if (open && bottomRef.current) {
      bottomRef.current.scrollIntoView({ behavior: "smooth" });
    }
  }, [entries, open]);

  if (!devMode) return null;

  function handleClear() {
    setEntries([]);
    callService("LogService.ClearEntries");
  }

  const panelHeight = maximized ? "h-[60vh]" : "h-48";

  return (
    <div className="border-t bg-[#1e1e1e] text-[13px] font-mono">
      {/* Toggle bar */}
      <div
        className="flex items-center justify-between px-3 py-1 cursor-pointer hover:bg-[#2a2a2a] select-none"
        onClick={() => setOpen(!open)}
      >
        <div className="flex items-center gap-2">
          {open ? (
            <ChevronDown className="h-3.5 w-3.5 text-gray-400" />
          ) : (
            <ChevronUp className="h-3.5 w-3.5 text-gray-400" />
          )}
          <span className="text-xs text-gray-400 uppercase tracking-wider">
            {t("console")}
          </span>
          <span className="text-xs text-gray-500">
            {entries.length} {t("entries")}
          </span>
        </div>
        {open && (
          <div className="flex items-center gap-1">
            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon"
                  className="h-5 w-5 text-gray-400 hover:text-gray-200 hover:bg-[#3a3a3a]"
                  onClick={(e) => {
                    e.stopPropagation();
                    setMaximized(!maximized);
                  }}
                >
                  {maximized ? (
                    <Minimize2 className="h-3 w-3" />
                  ) : (
                    <Maximize2 className="h-3 w-3" />
                  )}
                </Button>
              </TooltipTrigger>
              <TooltipContent>{maximized ? t("minimize") : t("maximize")}</TooltipContent>
            </Tooltip>
            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon"
                  className="h-5 w-5 text-gray-400 hover:text-gray-200 hover:bg-[#3a3a3a]"
                  onClick={(e) => {
                    e.stopPropagation();
                    handleClear();
                  }}
                >
                  <Trash2 className="h-3 w-3" />
                </Button>
              </TooltipTrigger>
              <TooltipContent>{t("clearLogs")}</TooltipContent>
            </Tooltip>
          </div>
        )}
      </div>

      {/* Log entries */}
      {open && (
        <div className={cn("overflow-auto", panelHeight)}>
          <div className="px-3 py-1 space-y-px">
            {entries.length === 0 && (
              <div className="text-gray-500 py-4 text-center text-xs">
                {t("noLogEntries")}
              </div>
            )}
            {entries.map((entry, i) => (
              <div key={i} className="flex gap-2 leading-5">
                <span className="text-gray-500 shrink-0">{entry.time}</span>
                <span
                  className={cn(
                    "shrink-0 w-12 uppercase",
                    levelColors[entry.level] || "text-gray-400",
                  )}
                >
                  {entry.level}
                </span>
                <span className="text-gray-300 break-all">{entry.message}</span>
              </div>
            ))}
            <div ref={bottomRef} />
          </div>
        </div>
      )}
    </div>
  );
}
