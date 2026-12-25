// The open thread and its messages, shared by the reading pane and the
// composer (which quotes the last message). A JMAP-shape batch:
//   0. `Thread/get` returns the ordered `email_ids` for the thread.
//   1. `Email/get` resolves `#0/list/0/email_ids` on the server.

import type { MethodResponse } from "@/lib/rpc";
import { rpc } from "@/lib/rpc";
import type { MessageData } from "./MessageView";

interface EmailGetBody {
  list?: MessageData[];
}

function findBody<T>(
  responses: MethodResponse[],
  callId: string,
): T | undefined {
  const matched = responses.find((r) => r[2] === callId);
  return matched ? (matched[1] as T) : undefined;
}

export function threadQuery(threadId: string) {
  return {
    queryKey: ["thread", threadId],
    queryFn: async () => {
      const responses = await rpc([
        ["Thread/get", { ids: [threadId] }, "0"],
        [
          "Email/get",
          {
            ids: "#0/list/0/email_ids",
            properties: [
              "from",
              "to",
              "cc",
              "subject",
              "message_id",
              "in_reply_to",
              "references",
              "reply_to",
              "date",
              "received_at",
              "body_html",
              "body_text",
              "attachments",
              "mailbox_id",
              "uidvalidity",
              "uid",
            ],
          },
          "1",
        ],
      ]);
      const body = findBody<EmailGetBody>(responses, "1");
      return { messages: body?.list ?? [] };
    },
  };
}
