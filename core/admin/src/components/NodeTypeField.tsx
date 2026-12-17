import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import type { Node } from "@phpanel/core-shared/lib/types";
import { nodes } from "../lib/api/admin";

export function NodeTypeField({ value, onChange }: {
  value: Node["node_type"];
  onChange: (value: Node["node_type"]) => void;
}) {
  const { t } = useTranslation();
  const [supportsStatic, setSupportsStatic] = useState(false);
  useEffect(() => {
    let stale = false;
    nodes.installer().then((r) => {
      if (!stale) setSupportsStatic(r.data?.static === true);
    }).catch(() => {
      // Keep hosting and DNS available if we cannot verify the installer.
      if (!stale) setSupportsStatic(false);
    });
    return () => { stale = true; };
  }, []);
  return (
    <div className="space-y-2">
      <Label htmlFor="nodeType">{t("nodeForm.nodeType")}</Label>
      <Select value={value} onValueChange={(v) => onChange(v as Node["node_type"])}>
        <SelectTrigger id="nodeType"><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="hosting">{t("nodeForm.nodeTypeHosting")}</SelectItem>
          {(supportsStatic || value === "static") && <SelectItem value="static">{t("nodeForm.nodeTypeStatic")}</SelectItem>}
          <SelectItem value="dns_only">{t("nodeForm.nodeTypeDnsOnly")}</SelectItem>
        </SelectContent>
      </Select>
      <p className="text-xs text-muted-foreground">{t(value === "static" ? "nodeForm.staticHint" : "nodeForm.nodeTypeHint")}</p>
    </div>
  );
}
