import { BrandLogo } from "../BrandLogo";
import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useAuthStore } from "../../stores/auth.store";
import { useWhitelabelStore } from "../../stores/whitelabel.store";
import { Badge } from "@phpanel/ui/components/badge";
import { Separator } from "@phpanel/ui/components/separator";
import { IconButton } from "../ui/icon-button";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { LogOut, User, Menu, Mail, Phone, Globe } from "lucide-react";

interface TopBarProps {
  onMenuClick?: () => void;
  showMenuButton?: boolean;
}

export function TopBar({ onMenuClick, showMenuButton }: TopBarProps) {
  const { t } = useTranslation();
  const user = useAuthStore((s) => s.user);
  const logout = useAuthStore((s) => s.logout);
  const settings = useWhitelabelStore((s) => s.settings);
  const fetchEffective = useWhitelabelStore((s) => s.fetchEffective);
  const [logoutDialogOpen, setLogoutDialogOpen] = useState(false);

  useEffect(() => {
    if (user) fetchEffective();
  }, [user, fetchEffective]);

  if (!user) return null;

  return (
    <header className="h-12 border-b bg-background px-4 flex items-center gap-3">
      {showMenuButton && (
        <IconButton size="icon-sm" tooltip={t("topbar.menu")} onClick={onMenuClick}>
          <Menu className="h-4 w-4" />
        </IconButton>
      )}

      {/* Whitelabel branding */}
      {settings && (settings.brand_name || settings.logo_url) && (
        <div className="flex min-w-0 items-center gap-2">
          {settings.logo_url && (
            <BrandLogo url={settings.logo_url} preview={settings.logo_preview}
              label={settings.brand_name || t("topbar.logo")} className="h-7 min-w-0" />
          )}
          {settings.brand_name && (
            <span
              className={`truncate text-sm font-semibold ${settings.logo_url ? "hidden sm:inline" : ""}`}
              style={settings.primary_color ? { color: settings.primary_color } : undefined}
            >
              {settings.brand_name}
            </span>
          )}
        </div>
      )}

      <div className="flex-1" />

      {/* Whitelabel contact info */}
      {settings && (settings.contact_email || settings.contact_phone || settings.contact_url) && (
        <div className="hidden lg:flex items-center gap-3 text-xs text-muted-foreground">
          {settings.contact_email && (
            <a href={`mailto:${settings.contact_email}`} className="flex items-center gap-1 hover:text-foreground transition-colors">
              <Mail className="h-3 w-3" />
              {settings.contact_email}
            </a>
          )}
          {settings.contact_phone && (
            <a href={`tel:${settings.contact_phone}`} className="flex items-center gap-1 hover:text-foreground transition-colors">
              <Phone className="h-3 w-3" />
              {settings.contact_phone}
            </a>
          )}
          {settings.contact_url && (
            <a href={settings.contact_url} target="_blank" rel="noopener noreferrer" className="flex items-center gap-1 hover:text-foreground transition-colors">
              <Globe className="h-3 w-3" />
              {(() => { try { return new URL(settings.contact_url).hostname; } catch { return settings.contact_url; } })()}
            </a>
          )}
          <Separator orientation="vertical" className="h-4" />
        </div>
      )}

      <div className="flex items-center gap-2 text-sm">
        <User className="h-4 w-4 text-muted-foreground hidden sm:block" />
        <span className="hidden sm:inline">{user.display_name || user.username}</span>
        <Badge variant="secondary" className="text-xs">
          {t(`topbar.role.${user.role}`)}
        </Badge>
      </div>

      <Separator orientation="vertical" className="h-5" />

      <IconButton
        size="icon-sm"
        tooltip={t("topbar.signOut")}
        onClick={() => setLogoutDialogOpen(true)}
      >
        <LogOut className="h-4 w-4" />
      </IconButton>

      <AlertDialog open={logoutDialogOpen} onOpenChange={setLogoutDialogOpen}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("topbar.signOutConfirm")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("topbar.signOutDescription")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => {
                setLogoutDialogOpen(false);
                logout();
              }}
            >
              {t("topbar.signOut")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </header>
  );
}
