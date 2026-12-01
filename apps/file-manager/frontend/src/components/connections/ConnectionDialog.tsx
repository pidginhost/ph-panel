import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { FolderOpen } from "lucide-react";
import { toast } from "sonner";
import { getConnectionsAPI } from "../../lib/client";
import { isDesktop } from "../../lib/runtime";
import type { Connection } from "../../lib/types";

interface ConnectionDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  connection: Connection | null;
  onSaved: () => void;
}

const emptyForm = {
  name: "",
  protocol: "local" as Connection["protocol"],
  host: "",
  port: 0,
  username: "",
  password: "",
  root_path: "",
  use_tls: true,
};

const defaultPorts: Record<string, number> = {
  local: 0,
  sftp: 22,
  ftp: 21,
  webdav: 443,
  cpanel: 2083,
  s3: 443,
};

export function ConnectionDialog({
  open,
  onOpenChange,
  connection,
  onSaved,
}: ConnectionDialogProps) {
  const { t } = useTranslation();
  const [form, setForm] = useState(emptyForm);
  const [testing, setTesting] = useState(false);

  useEffect(() => {
    if (connection) {
      setForm({
        name: connection.name,
        protocol: connection.protocol,
        host: connection.host,
        port: connection.port,
        username: connection.username,
        password: connection.password,
        root_path: connection.root_path,
        use_tls: connection.use_tls,
      });
    } else {
      setForm(emptyForm);
    }
  }, [connection, open]);

  function update(field: string, value: string | number) {
    setForm((prev) => ({ ...prev, [field]: value }));
  }

  function handleProtocolChange(protocol: string) {
    setForm((prev) => ({
      ...prev,
      protocol: protocol as Connection["protocol"],
      port: defaultPorts[protocol] || 0,
    }));
  }

  function close() {
    onOpenChange(false);
  }

  async function handleTest() {
    setTesting(true);
    try {
      await getConnectionsAPI().testConnection({
        ...form,
        id: connection?.id || "",
        last_used: connection?.last_used || "",
      } as Connection);
      toast.success(t("connectionSuccessful"));
    } catch (err) {
      toast.error(t("connectionFailed", { error: err }));
    } finally {
      setTesting(false);
    }
  }

  async function handleSave(e: React.FormEvent) {
    e.preventDefault();
    if (!form.name.trim()) return;
    try {
      await getConnectionsAPI().saveConnection({
        ...form,
        id: connection?.id || "",
        last_used: connection?.last_used || "",
      } as Connection);
      toast.success(connection ? t("connectionUpdated") : t("connectionAdded"));
      onSaved();
    } catch (err) {
      toast.error(t("failedToSave", { error: err }));
    }
  }

  async function handleDelete() {
    if (!connection?.id) return;
    try {
      await getConnectionsAPI().deleteConnection(connection.id);
      toast.success(t("connectionRemoved"));
      onSaved();
    } catch (err) {
      toast.error(t("failedToDelete", { error: err }));
    }
  }

  const isRemote = form.protocol !== "local";

  return (
    <Dialog open={open} onOpenChange={() => {}}>
      <DialogContent
        className="sm:max-w-lg"
        onPointerDownOutside={(e) => e.preventDefault()}
        onEscapeKeyDown={(e) => e.preventDefault()}
        onInteractOutside={(e) => e.preventDefault()}
        showCloseButton={false}
      >
        <form onSubmit={handleSave}>
          <DialogHeader>
            <DialogTitle>
              {connection ? t("editConnection") : t("newConnection")}
            </DialogTitle>
          </DialogHeader>

          <div className="grid gap-3 py-4">
            <div className="grid grid-cols-4 items-center gap-3">
              <Label className="text-right">{t("name")}</Label>
              <Input
                className="col-span-3"
                value={form.name}
                onChange={(e) => update("name", e.target.value)}
                placeholder="My Server"
                autoFocus
              />
            </div>

            <div className="grid grid-cols-4 items-center gap-3">
              <Label className="text-right">{t("protocol")}</Label>
              <Select
                value={form.protocol}
                onValueChange={handleProtocolChange}
              >
                <SelectTrigger className="col-span-3">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="local">{t("localDirectory")}</SelectItem>
                  <SelectItem value="sftp">{t("sftp")}</SelectItem>
                  <SelectItem value="ftp">{t("ftp")}</SelectItem>
                  <SelectItem value="webdav">{t("webdav")}</SelectItem>
                  <SelectItem value="cpanel">{t("cpanel")}</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {isRemote && (
              <>
                <div className="grid grid-cols-4 items-center gap-3">
                  <Label className="text-right">{t("host")}</Label>
                  <Input
                    className="col-span-2"
                    value={form.host}
                    onChange={(e) => {
                      const val = e.target.value;
                      update("host", val);
                      // Auto-update port when user pastes a URL with scheme
                      if (
                        val.startsWith("https://") &&
                        (form.port === 80 || form.port === 0)
                      ) {
                        update("port", 443);
                      } else if (
                        val.startsWith("http://") &&
                        (form.port === 443 || form.port === 0)
                      ) {
                        update("port", 80);
                      }
                    }}
                    placeholder={
                      form.protocol === "webdav"
                        ? "https://cloud.example.com"
                        : "server.example.com"
                    }
                  />
                  <Input
                    type="number"
                    value={form.port || ""}
                    onChange={(e) =>
                      update("port", parseInt(e.target.value) || 0)
                    }
                    placeholder={t("port")}
                  />
                </div>

                <div className="grid grid-cols-4 items-center gap-3">
                  <Label className="text-right">{t("username")}</Label>
                  <Input
                    className="col-span-3"
                    value={form.username}
                    onChange={(e) => {
                      const val = e.target.value;
                      update("username", val);
                      // Auto-fill remote path based on username
                      if (val && !form.root_path) {
                        if (
                          form.protocol === "cpanel" ||
                          form.protocol === "ftp" ||
                          form.protocol === "sftp"
                        ) {
                          update("root_path", `/home/${val}`);
                        }
                      }
                    }}
                    placeholder="user"
                  />
                </div>

                <div className="grid grid-cols-4 items-center gap-3">
                  <Label className="text-right">
                    {form.protocol === "cpanel" ? t("apiToken") : t("password")}
                  </Label>
                  <div className="col-span-3">
                    <Input
                      type="password"
                      value={form.password}
                      onChange={(e) => update("password", e.target.value)}
                    />
                    {form.protocol === "cpanel" && (
                      <p className="text-xs text-muted-foreground mt-1">
                        {t("createApiTokenHint")}
                      </p>
                    )}
                  </div>
                </div>

                {form.protocol === "ftp" && (
                  <div className="grid grid-cols-4 items-center gap-3">
                    <div />
                    <div className="col-span-3 flex items-center gap-2">
                      <Checkbox
                        id="ftp-use-tls"
                        checked={form.use_tls}
                        onCheckedChange={(checked) =>
                          setForm((prev) => ({
                            ...prev,
                            use_tls: Boolean(checked),
                          }))
                        }
                      />
                      <Label htmlFor="ftp-use-tls">{t("requireTLS")}</Label>
                    </div>
                  </div>
                )}
              </>
            )}

            <div className="grid grid-cols-4 items-center gap-3">
              <Label className="text-right">
                {isRemote ? t("remotePath") : t("directory")}
              </Label>
              <div className={`col-span-3 flex gap-2 ${!isRemote && isDesktop ? "" : ""}`}>
                <Input
                  className="flex-1"
                  value={form.root_path}
                  onChange={(e) => update("root_path", e.target.value)}
                  placeholder={isRemote ? "/home/user" : "/Users/you/Documents"}
                />
                {!isRemote && isDesktop && (
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    onClick={async () => {
                      try {
                        const dir = await getConnectionsAPI().browseDirectory?.();
                        if (dir) update("root_path", dir);
                      } catch (err) {
                        toast.error(String(err));
                      }
                    }}
                    title={t("browse")}
                  >
                    <FolderOpen className="h-4 w-4" />
                  </Button>
                )}
              </div>
            </div>
          </div>

          <DialogFooter className="gap-2">
            {connection && (
              <Button
                type="button"
                variant="destructive"
                size="sm"
                onClick={handleDelete}
                className="mr-auto"
              >
                {t("delete")}
              </Button>
            )}
            <Button type="button" variant="outline" onClick={close}>
              {t("cancel")}
            </Button>
            <Button
              type="button"
              variant="outline"
              onClick={handleTest}
              disabled={testing}
            >
              {testing ? t("testing") : t("test")}
            </Button>
            <Button type="submit" disabled={!form.name.trim()}>
              {connection ? t("save") : t("add")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
