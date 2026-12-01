import { useEffect, useState, useCallback } from "react";
import { Search, Package, Check, X, Loader2 } from "lucide-react";
import { Input } from "@phpanel/ui/components/input";
import { Button } from "@phpanel/ui/components/button";
import { toast } from "sonner";
import { getDatabaseAPI } from "../../lib/client";
import { useDatabaseStore } from "../../stores/database.store";
import type { ExtensionInfo } from "../../lib/types";
import { cn } from "@phpanel/ui/lib/utils";

export function ExtensionsPanel() {
  const { selectedDatabase } = useDatabaseStore();
  const [extensions, setExtensions] = useState<ExtensionInfo[]>([]);
  const [loading, setLoading] = useState(false);
  const [filter, setFilter] = useState("");
  const [toggling, setToggling] = useState<string | null>(null);

  const loadExtensions = useCallback(async () => {
    if (!selectedDatabase) return;
    setLoading(true);
    try {
      const exts = await getDatabaseAPI().listExtensions(selectedDatabase);
      setExtensions(exts || []);
    } catch {
      setExtensions([]);
    } finally {
      setLoading(false);
    }
  }, [selectedDatabase]);

  useEffect(() => {
    loadExtensions();
  }, [loadExtensions]);

  async function handleToggle(ext: ExtensionInfo) {
    setToggling(ext.name);
    try {
      if (ext.installed) {
        await getDatabaseAPI().disableExtension(selectedDatabase, ext.name);
        toast.success(`Extension "${ext.name}" disabled`);
      } else {
        await getDatabaseAPI().enableExtension(selectedDatabase, ext.name);
        toast.success(`Extension "${ext.name}" enabled`);
      }
      await loadExtensions();
    } catch (err) {
      toast.error(`Failed: ${err}`);
    } finally {
      setToggling(null);
    }
  }

  if (!selectedDatabase) {
    return (
      <div className="flex-1 flex items-center justify-center text-muted-foreground text-sm gap-2">
        <Package className="w-5 h-5" />
        Select a database to manage extensions
      </div>
    );
  }

  if (loading) {
    return (
      <div className="flex-1 flex items-center justify-center text-muted-foreground text-sm">
        Loading extensions...
      </div>
    );
  }

  const filtered = filter
    ? extensions.filter(
        (e) =>
          e.name.toLowerCase().includes(filter.toLowerCase()) ||
          e.comment.toLowerCase().includes(filter.toLowerCase()),
      )
    : extensions;

  const installed = filtered.filter((e) => e.installed);
  const available = filtered.filter((e) => !e.installed);

  return (
    <div className="flex-1 flex flex-col overflow-hidden p-3 gap-3">
      <div className="flex items-center gap-2 shrink-0">
        <div className="relative flex-1">
          <Search className="absolute left-2 top-1/2 -translate-y-1/2 w-3.5 h-3.5 text-muted-foreground" />
          <Input
            className="pl-8 h-8 text-sm"
            placeholder="Search extensions..."
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
        </div>
        <span className="text-xs text-muted-foreground shrink-0">
          {extensions.filter((e) => e.installed).length} installed / {extensions.length} available
        </span>
      </div>

      <div className="flex-1 overflow-auto">
        {installed.length > 0 && (
          <>
            <div className="text-xs font-medium text-muted-foreground uppercase tracking-wider mb-2">
              Installed ({installed.length})
            </div>
            <div className="grid gap-1 mb-4">
              {installed.map((ext) => (
                <ExtensionRow
                  key={ext.name}
                  ext={ext}
                  toggling={toggling === ext.name}
                  onToggle={() => handleToggle(ext)}
                />
              ))}
            </div>
          </>
        )}

        {available.length > 0 && (
          <>
            <div className="text-xs font-medium text-muted-foreground uppercase tracking-wider mb-2">
              Available ({available.length})
            </div>
            <div className="grid gap-1">
              {available.map((ext) => (
                <ExtensionRow
                  key={ext.name}
                  ext={ext}
                  toggling={toggling === ext.name}
                  onToggle={() => handleToggle(ext)}
                />
              ))}
            </div>
          </>
        )}

        {filtered.length === 0 && (
          <div className="text-center text-muted-foreground text-sm py-8">
            No extensions found
          </div>
        )}
      </div>
    </div>
  );
}

function ExtensionRow({
  ext,
  toggling,
  onToggle,
}: {
  ext: ExtensionInfo;
  toggling: boolean;
  onToggle: () => void;
}) {
  return (
    <div
      className={cn(
        "flex items-center gap-3 px-3 py-2 rounded-lg border text-sm",
        ext.installed ? "bg-green-50 dark:bg-green-950/20 border-green-200 dark:border-green-900" : "bg-background",
      )}
    >
      <Package className={cn("w-4 h-4 shrink-0", ext.installed ? "text-green-600" : "text-muted-foreground")} />
      <div className="flex-1 min-w-0">
        <div className="flex items-center gap-2">
          <span className="font-medium text-xs">{ext.name}</span>
          <span className="text-[10px] text-muted-foreground font-mono">
            {ext.installed ? ext.installed_version : ext.default_version}
          </span>
        </div>
        {ext.comment && (
          <div className="text-[11px] text-muted-foreground truncate">{ext.comment}</div>
        )}
      </div>
      <Button
        variant={ext.installed ? "ghost" : "outline"}
        size="sm"
        className={cn("h-7 text-xs gap-1 shrink-0", ext.installed && "text-destructive hover:text-destructive")}
        disabled={toggling}
        onClick={onToggle}
      >
        {toggling ? (
          <Loader2 className="w-3 h-3 animate-spin" />
        ) : ext.installed ? (
          <><X className="w-3 h-3" /> Disable</>
        ) : (
          <><Check className="w-3 h-3" /> Enable</>
        )}
      </Button>
    </div>
  );
}
