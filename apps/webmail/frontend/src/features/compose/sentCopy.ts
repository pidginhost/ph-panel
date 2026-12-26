// The server delivers a message first and then saves its copy in Sent.

export interface EmailSendBody {
  sent_copy_saved?: boolean;
}

export const sentCopyMissing = (result: EmailSendBody | undefined) =>
  result?.sent_copy_saved === false;

export const SENT_COPY_NOTICE =
  "Your message was sent, but its copy was not saved in the Sent folder.";
