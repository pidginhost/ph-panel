import { useTranslation } from "react-i18next";
import { Link, useLocation, useNavigate } from "react-router";
import { ExternalLink, MoreHorizontal, PanelRightOpen, Trash2 } from "lucide-react";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { formatMB } from "@phpanel/core-shared/lib/format";
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@phpanel/ui/components/dropdown-menu";
import { Progress } from "@phpanel/ui/components/progress";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { MailboxStatusBadges } from "./MailboxStatusBadges";
import { openWebmail } from "./open-webmail";

interface MailboxTableProps {
  mailboxes: EmailAccount[];
  addressOf: (mailbox: EmailAccount) => string;
  webmailEnabled: boolean;
  emptyMessage: string;
}

export function MailboxTable({ mailboxes, addressOf, webmailEnabled, emptyMessage }: MailboxTableProps) {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  // The detail page links back to the list with the same filter.
  const detailState = { listSearch: location.search };

  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{t("emailPage.address")}</TableHead>
          <TableHead className="w-64">{t("emailPage.storage")}</TableHead>
          <TableHead className="w-40">{t("emailPage.status")}</TableHead>
          <TableHead className="w-16 text-right"><span className="sr-only">{t("emailPage.actions")}</span></TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {mailboxes.map((mailbox) => {
          const address = addressOf(mailbox);
          const percent = mailbox.quota_mb > 0 ? Math.min(100, Math.round((mailbox.used_mb / mailbox.quota_mb) * 100)) : 0;
          const usage = t("emailPage.storageUsage", { used: formatMB(mailbox.used_mb), quota: formatMB(mailbox.quota_mb) });
          return (
            <TableRow key={mailbox.id}>
              <TableCell>
                <Link to={`/email/${mailbox.id}`} state={detailState} className="font-medium hover:underline">
                  {address}
                </Link>
                {mailbox.autoresponder_enabled && (
                  <div><Badge variant="secondary" className="mt-1">{t("emailPage.autoReplyOn")}</Badge></div>
                )}
              </TableCell>
              <TableCell>
                <Progress
                  value={percent}
                  aria-label={t("emailPage.storageUsageLabel", { address })}
                  getValueLabel={() => usage}
                  className={percent >= 90 ? "bg-destructive/20 [&>*]:bg-destructive" : undefined}
                />
                <span className="mt-1 block text-xs text-muted-foreground">{usage}</span>
              </TableCell>
              <TableCell>
                <div className="flex flex-wrap gap-1">
                  <MailboxStatusBadges mailbox={mailbox} />
                </div>
              </TableCell>
              <TableCell className="text-right">
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button variant="ghost" size="icon-sm" aria-label={t("emailPage.mailboxActions", { address })}>
                      <MoreHorizontal className="h-4 w-4" aria-hidden />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem onSelect={() => navigate(`/email/${mailbox.id}`, { state: detailState })}>
                      <PanelRightOpen aria-hidden />{t("emailPage.openMailbox")}
                    </DropdownMenuItem>
                    {webmailEnabled && (
                      <DropdownMenuItem onSelect={() => void openWebmail(t)}>
                        <ExternalLink aria-hidden />{t("emailPage.openWebmail")}
                      </DropdownMenuItem>
                    )}
                    <DropdownMenuSeparator />
                    {/* The delete section offers an export and asks for the address to be typed. */}
                    <DropdownMenuItem variant="destructive" onSelect={() => navigate(`/email/${mailbox.id}/delete`, { state: detailState })}>
                      <Trash2 aria-hidden />{t("common.delete")}
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
              </TableCell>
            </TableRow>
          );
        })}
        {mailboxes.length === 0 && (
          <TableRow>
            <TableCell colSpan={4} className="text-center text-muted-foreground">{emptyMessage}</TableCell>
          </TableRow>
        )}
      </TableBody>
    </Table>
  );
}
