import { NO_VALUE } from "../lib/format";

export interface AccountIdentity {
  username?: string;
  main_domain?: string;
  email?: string;
  contact?: { first_name?: string; last_name?: string; email?: string };
}

function customerName({ contact }: AccountIdentity) {
  return [contact?.first_name, contact?.last_name].filter(Boolean).join(" ");
}

export function matchesIdentity(account: AccountIdentity, value: string) {
  const query = value.trim().toLowerCase();
  return [account.username, account.main_domain, account.email, customerName(account), account.contact?.email]
    .some((field) => field?.toLowerCase().includes(query));
}

export function AccountIdentityCell({ account }: { account: AccountIdentity }) {
  const name = customerName(account);
  const email = account.contact?.email || account.email;
  return (
    <div className="flex max-w-64 flex-col items-start">
      <span className="font-medium">{account.username || NO_VALUE}</span>
      {name && <span className="whitespace-normal break-words">{name}</span>}
      {email && !email.endsWith("@service.invalid") && (
        <span className="text-xs text-muted-foreground whitespace-normal break-all">{email}</span>
      )}
    </div>
  );
}
