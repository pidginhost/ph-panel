import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Copy, Eye, EyeOff, KeyRound } from "lucide-react";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { generatePassword } from "../../lib/password";

interface PasswordFieldsProps {
  passwordId: string;
  confirmId: string;
  passwordLabel: string;
  confirmLabel: string;
  password: string;
  confirm: string;
  onPasswordChange: (value: string) => void;
  onConfirmChange: (value: string) => void;
  required?: boolean;
}

// PasswordFields is the password and confirmation pair of the mailbox
// forms, with show, copy and generate. A generated password is shown, since
// it has to be copied before the form is sent.
export function PasswordFields({
  passwordId, confirmId, passwordLabel, confirmLabel, password, confirm, onPasswordChange, onConfirmChange, required,
}: PasswordFieldsProps) {
  const { t } = useTranslation();
  const [show, setShow] = useState(false);
  const type = show ? "text" : "password";

  function fillGenerated() {
    const generated = generatePassword();
    onPasswordChange(generated);
    onConfirmChange(generated);
    setShow(true);
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(password);
      toast.success(t("emailPage.passwordCopied"));
    } catch {
      toast.error(t("emailPage.passwordCopyFailed"));
    }
  }

  return (
    <>
      <div className="space-y-1.5">
        <Label htmlFor={passwordId}>{passwordLabel}</Label>
        <div className="flex items-center gap-1">
          <Input
            id={passwordId}
            type={type}
            autoComplete="new-password"
            value={password}
            onChange={(event) => onPasswordChange(event.target.value)}
            required={required}
          />
          <IconButton
            type="button"
            size="icon-sm"
            tooltip={show ? t("emailPage.hidePassword") : t("emailPage.showPassword")}
            onClick={() => setShow((current) => !current)}
          >
            {show ? <EyeOff className="h-3.5 w-3.5" aria-hidden /> : <Eye className="h-3.5 w-3.5" aria-hidden />}
          </IconButton>
          <IconButton
            type="button"
            size="icon-sm"
            tooltip={t("emailPage.copyPassword")}
            disabled={!password}
            onClick={() => void copy()}
          >
            <Copy className="h-3.5 w-3.5" aria-hidden />
          </IconButton>
          <Button type="button" variant="outline" size="sm" onClick={fillGenerated}>
            <KeyRound className="mr-1 h-3.5 w-3.5" aria-hidden />
            {t("emailPage.generatePassword")}
          </Button>
        </div>
      </div>
      <div className="space-y-1.5">
        <Label htmlFor={confirmId}>{confirmLabel}</Label>
        <Input
          id={confirmId}
          type={type}
          autoComplete="new-password"
          value={confirm}
          onChange={(event) => onConfirmChange(event.target.value)}
          required={required}
        />
      </div>
    </>
  );
}
