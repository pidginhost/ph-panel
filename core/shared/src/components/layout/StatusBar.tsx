import { useState, useEffect } from "react";

export function StatusBar() {
  const [version, setVersion] = useState<string | null>(null);

  useEffect(() => {
    fetch("/api/info")
      .then((r) => r.json())
      .then((d) => setVersion(d.version))
      .catch(() => {});
  }, []);

  return (
    <div className="h-6 flex items-center justify-end px-3 border-t text-xs text-muted-foreground bg-muted/30 shrink-0">
      {version && <span>v{version.replace(/^v/, "")}</span>}
    </div>
  );
}
