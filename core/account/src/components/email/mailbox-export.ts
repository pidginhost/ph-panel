import { emailAccounts as emailAccountsApi } from "../../lib/api/account";

// downloadMailboxExport streams the mailbox's Maildir archive and hands it
// to the browser as a file download.
export async function downloadMailboxExport(id: string, address: string): Promise<void> {
  const res = await emailAccountsApi.exportMailbox(id);
  const url = URL.createObjectURL(res.blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = res.filename || `${address}.maildir.tar.gz`;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  URL.revokeObjectURL(url);
}
