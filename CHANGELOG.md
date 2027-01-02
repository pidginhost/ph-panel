# Changelog

All notable changes to this project are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.12.0] - 2027-01-02

Paired with server agent 1.12.0. Upgrade the agents first, then the panel. There is no database migration. Create a DNS zone before you add a second nameserver: without one it never becomes active.

### Added

- A static node can also be a nameserver: turn on "DNS server" for it, with a server agent newer than 1.11.0 that has DNS enabled.
- An owner can turn on a DNS zone for one static site with "Turn on DNS", and the account then edits its records in the DNS tab; resending the account to its node adds no address to that zone.

### Changed

- The records at the panel's nameserver names can no longer be changed from an account or an import, and a domain or account whose zone holds them cannot be deleted.
- After going back to an earlier panel, every edit of a static node turns its DNS switch off, and the edit is refused once the node is an active nameserver.
- Static accounts without a DNS zone can move to another node while the DNS cluster is active.

## [1.11.0] - 2026-12-27

Paired with server agent 1.11.0. Upgrade the agents first, then the panel. The panel applies migration 214 when it starts. Once a node offers the setting for earlier versions, never downgrade its agent. To go back to an earlier panel, follow "Rollback past migration 214" in the release process guide.

### Added

- Customers can keep up to 5 earlier versions of each static site in their own disk space, storing only the files that changed. One setting covers all sites of the account, and turning it off asks before it deletes the versions. It is off for new accounts and on for accounts that already have versions to go back to.
- The list of versions shows the time of each version, the space it takes, and whether some of its files are gone. Going back to such a version lists the files and asks again.
- Billing integrations can read and change the setting for earlier versions, and see which versions are incomplete.
- The audit log can be filtered by changes to the setting for earlier versions.

### Changed

- Static nodes with the new agent need no separate release volume. Orders check the space for homes only, and versions on an existing volume move into the homes. The operator guide has the steps for taking the volume out of use.

## [1.10.0] - 2026-12-26

Paired with server agent 1.10.0. This release has no database migration.

### Changed

- DNS Manager lists the records an import would skip and asks before it replaces a PH Panel zone.
- Forwarding a message in webmail now includes its attachments.
- Webmail says when an invitation could not change your calendar.
- Owners and resellers signed in as a customer can no longer create or rotate that customer's API tokens.

### Fixed

- Updating WordPress from the panel now works on accounts with large backups. Keep the domain page open until the update is done.
- Webmail no longer reports a delivered message as failed when only its copy in Sent could not be saved.

## [1.9.0] - 2026-12-25

Paired with server agent 1.9.0. Apply migration 213 during the upgrade. Apps that were open before the upgrade must be opened again from the panel.

### Changed

- Size temporary space for one incoming Static site when checking managed release capacity for large accounts. Keep the existing rollback and node reserve.

- Listing published static sites now fetches their routing settings in batches on agents that support it.

- Show the most urgent Static storage alert on the Owner dashboard at 70%, 80%, 90% and 95%. Pause new Static orders at 95% of usable space or inodes on any volume.

### Added

- Billing integrations can check Static plan limits, node availability and free storage before taking payment with `POST /api/service/v1/capacity`.

### Security

- Only tenants signed in as themselves can launch apps that connect directly to a saved service.
- Parallel sign-ins share the same limit, and a successful sign-in clears only that user's earlier failures.
- Resellers lose tenant access as soon as the account changes hands.
- Tenant sessions end when any operator who opened them is suspended, deleted or changes password.

### Fixed

- An app turned off for an account can no longer be opened from a direct link.
- Main domain changes reject invalid, excessively long or conflicting names, even when another account claims a domain during the edit.
- Switching tables during a save leaves new drafts intact, and retrying a failed save skips rows already saved.
- PostgreSQL exports keep tabs and line breaks, and SQLite exports keep text after embedded null characters.
- The file manager detects more name conflicts and can create files in writable local and WebDAV folders that hide their contents.
- FTP archives stop if files grow beyond the archive limits.
- Manager tabs no longer reuse cached account data after switching accounts.
- Sites and DNS zones keep their latest settings when changes overlap, even during account setup or after a domain is removed and added again.
- A domain moved between accounts keeps its current site, even when the original account takes the name back during an update.
- Cron jobs and database user grants keep the latest changes when updates arrive out of order.
- The DNS tab and API now refuse records the nameserver cannot use, which stopped later DNS changes of the domain, and accept full names such as www.example.com.
- DNS zone import now reads normal zone files, including repeated names, multi-line values and $ORIGIN, and lists every record it skips with the reason.
- Importing a zone file without any usable record now says so and leaves the DNS records of the domain unchanged.
- DNS Manager keeps refused imports open for correction, and a refused import no longer creates a DNS zone.
- Publishing DNS changes now reports a failure if the domain was removed before delivery.
- DNS imports skip malformed names that would put records on the wrong host.
- Exporting and importing a DNS zone preserves long TXT records, escaped spaces, quoted values and relative names.
- Creating a subdomain, mailbox or forwarder now says that it already exists only when that is the reason it failed.
- DNS edits preserve omitted priorities and comments, leave unchanged values alone and report duplicate records.
- Failed app installs free unused databases for a retry and keep existing databases and those another app now uses.
- The limit on Git repositories now also holds when several are created at the same moment.
- Browsers report interrupted file, access log and mailbox downloads as failed, and large transfers get more time.
- Cron jobs now refuse oversized schedules and times the server cannot run.
- Password protection now refuses folder names and sign-in messages the web server cannot use.
- Protected folders now require the name shown in the file manager and reject encoded characters even beside a literal percent sign.
- A folder saved earlier under such a name is now shown as not protected and no longer holds up the account's other web changes.
- A redirect and a protected folder can no longer be set on the same path, which stopped the account's web changes.
- Static site work left unfinished now waits quietly while the account is on billing hold and resumes when the hold ends.
- A removed domain no longer keeps a DNS zone that blocks its next owner or changes to its node.
- Servers can resend events, metrics and usage updates after a temporary database failure.
- Invalid server timestamps no longer hide fleet health or event listings.
- Command-line cPanel imports now stop if the destination server never finishes the upload or import.
- App upgrades finish when ufw is missing or inactive and stop if its status cannot be read.
- Retrying setup after a panel shutdown can reuse a server the provider just created.
- Saving backup settings and testing the repository now time out if the server stops responding.
- Starting another panel replica leaves active server setups alone and abandoned setups become retryable without a restart.
- A silent server no longer holds a restore open indefinitely.
- Upgrades keep explicitly empty lists of trusted proxies for the panel and Webmail.
- Requests with made-up HTTP methods no longer make the panel and Webmail use more and more memory.
- One server that reports broken usage figures no longer empties the fleet and account lists or zeroes the dashboard totals.
- One event the panel cannot store no longer stops all later events and usage figures from that server.
- One misbehaving DNS server can no longer stall DNS updates for the others or exhaust the panel's memory.
- Backups, restores and other long operations no longer fail after about two minutes on servers with an older agent.
- One server that stops answering no longer blocks backups, resource checks and cPanel migrations on all other servers.
- Retrying a server's setup twice at once no longer creates a second server at the provider.
- Upgrading a panel behind HTTPS no longer makes all visitors share one login lockout and one request limit.
- Panel and app upgrades respect existing ufw port restrictions, including application profiles.
- Panel and app programs now belong to root, so a compromised web app cannot replace a program that root runs.
- Builds from source keep the same versions of shared controls and virtual lists when refreshing dependencies.
- Webmail refreshes sidebar counts even when you open a folder just as new mail arrives.
- Webmail no longer shows an empty message list now and then when you switch to a folder that has mail.
- The database manager runs each query in the selected database when two MySQL databases are used at the same time over a direct connection.
- SQL exports from a direct database connection keep quotes, backslashes, line breaks, binary data and dates intact, and importing one never runs stored text as a command.
- Editing or deleting a row with a very large numeric key over a direct database connection changes that row and not its neighbour.
- PostgreSQL databases can be changed from the web database manager: edit rows, create, alter and drop tables and indexes, and export a table.
- Table exports download again in the web database manager, and one that fails partway shows an error and never saves an incomplete file as finished.
- The database manager applies edits and deletions to the rows you chose, even after you sort, filter, change page or switch tables.
- The file manager no longer opens text files in older encodings for editing, so saving can no longer replace their accented letters.
- Compressing files over FTP reports an error when a file cannot be read, and no longer leaves it out of the archive without a message.
- Creating, renaming, moving or pasting an item in the file manager no longer replaces another one with the same name.
- New files and folders can be created in the top folder of the web file manager.
- When you switch accounts, open database, file and DNS manager tabs ask you to reopen them before continuing.
- Webmail always opens, moves and deletes the message shown in the row, also when new mail arrives just after another message is removed.
- Webmail calendars show short hourly series and extra dates, and warn when they cannot show every occurrence.
- CalDAV clients receive events that start at the beginning of a sync window or continue into it.
- CalDAV clients that ask webmail for a date range now receive birthdays saved without a year.
- Answering an invitation for one occurrence in webmail leaves the rest of the series intact.
- Webmail shows invitations and calendar events sent from Outlook and Exchange at the right time.
- Declining an invitation you accepted before in webmail now removes the event from your calendar.
- Webmail invitations leave your own events and events from other organizers unchanged.
- The webmail calendar updates right after you answer an invitation.
- The webmail calendar tells you when it cannot show every event, and one very large event no longer hides the others.
- Webmail shows subjects and names written in older character sets, and sends attachments whose names contain quotes or accents correctly.
- Messages sent from webmail carry the display name and reply-to address of the chosen identity.
- Signing in to webmail with another mailbox no longer shows or saves mail from the previous one, and a failed sign-out is reported.
- Webmail lets you sign in again after a session expires and keeps unfinished replies and uploads with their original mailbox.
- The webmail composer keeps text and attachments that you add while a draft is being saved.
- The webmail composer shows the text of saved drafts and chosen templates.
- Webmail keeps private replies from going to other recipients when the sender is missing or asks you to reply to yourself.
- Replies sent from webmail stay in the same conversation for the people who receive them.
- External web links in webmail messages open in a new tab, and long messages get a taller frame that you can resize.
- Quoted messages no longer change the appearance of the webmail composer.
- Reply, Reply all and Forward in webmail open with the recipients, subject and quoted message filled in, and keep text started in the quick reply.

## [1.8.0] - 2026-12-21

Paired with server agent 1.8.0. Apply migrations 211 and 212 during the upgrade to enable traffic accounting and storage alerts.

### Added

- Warn the Owner when a static node runs low on disk space or inodes. Notify at 70%, 85% and 95% and report unavailable storage.
- Select the agent's localized traffic pause page on a traffic-only hold and preserve billing holds when a customer upgrades.
- Record up to 12 UTC months of traffic per account and enforce the cap down to the byte. Include current site totals in the service API.
- Add a site-scoped inventory for incremental static deployments. Owners can opt into archives up to 1,100 MiB. The default stays at 512 MiB.
- Show the one-version rollback policy in English and Romanian. Signal complete inventories so unchanged builds can skip publication.

### Fixed

- The GitHub mirror recognizes a reviewed test fixture and can publish the original 1.7.0 release assets.

## [1.7.0] - 2026-12-18

Paired with server agent 1.7.0. Connect a billing system to sell static hosting with separate plans for each package. Apply the panel migrations before sending customer contacts.

### Added

- Owners and resellers can find accounts by customer email or optional first and last names, including accounts created by a connected billing system.
- The admin and account portals have distinct tab icons and desktop sign-in illustrations. Custom account branding keeps its own sign-in background.

- Owners can sell static hosting directly on one node and let a billing system choose a different approved plan for each product.
- Owners can give a billing system access to its own static accounts, sites and deployments, with separate billing holds and a record of each change.
- Domains get CAA records that allow only Let's Encrypt and ZeroSSL, with a switch on the domain page to turn them off.
- Operators can add the certificate authority of a custom ACME setup to the CAA records of every domain.
- The documentation now has an API reference and an OpenAPI file listing every panel route, who may call it, and the token scopes it accepts.
- The node checks warn when they cannot confirm that a mail server's hostname authorizes its addresses to send forwarded mail.
- Owners can give each server a pool of dedicated IP addresses and see whether the server carries each one, its reverse DNS and its blocklist status.
- Accounts on a plan with a dedicated IP get an address from their server's pool, with their sites, DNS and mail on it.
- Account lists show the dedicated addresses each account holds.
- Outlook can now find the mail settings of hosted domains, and keeps finding them after the panel hostname changes.

### Changed

- The broken Swagger page is no longer available in the panel.
- Creating an account on a plan with a dedicated IP, or moving one to such a plan or to another server, is refused when the server has no free address.
- Custom runtimes must serve the socket the server hands them; a runtime whose arguments name the socket path is refused when pushed. See the operator guide.

### Security

- Webmail images now require a BusyBox version that fixes CVE-2026-124747.
- The panel reads forwarded client addresses from the trusted end of the proxy chain. The HTTPS installer trusts its local nginx unless the operator has already configured trusted proxies.

### Fixed

- A billing suspension now appears in the account portal, including during impersonation. The account list explains where to lift it and distinguishes any separate manual suspension.
- Saved HTTPS logos now display in the branding preview and header, including in dark mode.

- Static node installation lets tenant workers run and nginx serve certificate challenges while keeping agent state private.

- A mistyped CAA record is now refused with the reason in the DNS tab and skipped in cPanel migrations, instead of stopping the domain's DNS updates.
- A late installation check can no longer mark a working app as failed or delete its database.
- Uninstalling an app no longer deletes a WordPress site inside its folder after the domain's folder changed, and leaves none of its scheduled jobs behind.
- Scheduled jobs now run in the correct folder for apps installed on domains with a relative or default folder.
- Uninstalling an app removes it from the folder it was installed into, even after the domain's folder changed, and its cron jobs keep using that folder.
- Uninstalling an app no longer deletes other websites or apps in its folder; the panel names what is there and offers to keep the app's files.
- Uninstalling an older app whose folder the panel does not know deletes no files and offers the same choice.
- An app's cron jobs are no longer lost when the panel cannot read the database at the moment the install finishes.
- Installing an app over files left by an earlier install of it now fails with the reason when the app got a new database.
- Uninstalling a failed app install, or one over files that were already there, keeps the files, and a running install cannot be uninstalled.
- When the server can no longer say how an app install ended, the app is listed as not confirmed and keeps its database until you uninstall it.
- A failed install keeps its new database when it cannot be deleted at once, and uninstalling the entry tries again.
- The audit log no longer loses the actions of clients with a long IPv6 address.
- Uninstalling an app no longer deletes the folders of imported subdomains inside its own.
- Uninstalling WordPress removes the installation and its database from the folder it was installed into, even after the domain's folder changed.
- Uninstalling WordPress deletes files only of a WordPress the panel installed that uses its database; other WordPress sites in the folder stay.
- Uninstalling WordPress keeps its database when the server does not find it in its folder, and offers to remove both after a second confirmation.
- Uninstalling WordPress no longer deletes a database that an app uses; the panel names the app to uninstall first.
- When the server removed a WordPress but could not report it, the next uninstall finishes the job and reports the files as deleted.
- Uninstalling a failed WordPress install, or one that found another WordPress in the folder, removes only its entry and new database; a running install cannot be uninstalled.
- Uninstalling WordPress deletes nothing when the panel does not know its folder or another site uses it, and offers to keep the files.
- A WordPress installed from the app catalog can now be uninstalled only from the list of installed apps.
- The WordPress list and updates keep working after the domain's folder changes, and an update no longer changes another WordPress in that folder.
- Customers can no longer add a fleet nameserver or a name below it as a domain.
- Mail and saved forwarders for a new domain stay off until the account verifies ownership.
- Mail stops for existing domains that match or contain operator hostnames unless an owner confirms them.
- PHP, Python and Node.js sites can no longer read other accounts' names or the server's configuration, and can now write large files. Needs the matching server agent.

## [1.6.0] - 2026-12-17

Paired with server agent 1.6.0. Customers can publish a static site from the domain page or with `phctl static deploy` and a site token. Operators can enroll a dedicated static node with the bundled agent.

### Added

- Developers can test phctl publishing and rollback locally on both hosting and dedicated static accounts.
- Operators can enroll dedicated static nodes and create static plans with separate account placement and limits.
- Static accounts can publish each domain, add up to ten names per site and choose which name visitors see.
- Static plans can accept new domains during a node outage. Recovery sends the unpublished page and reconciles aliases with the sites that own them.
- Each GitHub release now includes its release notes, deploy bundle and checksum, and release candidates are marked as prereleases.
- Static hosting can be turned on and off for a main or addon domain through the account API. Turning it on is refused while an application or WordPress lives in the domain's folder, and while it is on the panel refuses new installs on the domain and changes to its folder. Turning it off gives the domain and the parked domains that follow it their previous folder back, and can delete every uploaded version.
- The account API can open a deploy of a static site and returns a one-time ticket that uploads the site's archive in parts, resumes an interrupted upload, and finishes it, from a CI job or from a listed billing page in the customer's browser. Operators can lower the size limits of an upload.
- A finished deploy of a static site goes live on its server, in the order the deploys were finished. The first one moves the domain and its parked domains to the site, and moves them back if the server does not start serving it. The webhook events `static_site.deployed` and `static_site.deploy_failed` report how a deploy ended.
- The account API lists the versions of a static site that are on its server, makes an earlier one live again, and deletes one that is not live. On a site without a live version, the one its server still points to can be deleted once it is the only one. When a version cannot go live, the answer says why, with the line for an error in its settings file, and the site goes on as it was.
- Moves check the destination can serve live static sites, restores follow the version in the backup, and cPanel imports leave static sites alone. Removing a domain deletes its uploaded versions unless its files are shared or kept.
- The static site guide includes a CI upload example, routing rules and help for failed deploys.
- The domain page now publishes static sites from ZIP and tar.gz archives and manages versions. Customers can limit a deploy token to one site, and owners can lower upload limits in Fleet settings.
- The cPanel import lists each site's .htaccess rules, recreates those a domain feature matches exactly, and says which PH Panel covers and which need attention.
- Domains get a Site rules tab for headers, blocked paths, PHP app folders, browser caching and a preferred www or bare name, and redirects can cover whole folders.

### Changed

- When the agent refuses a rollback, the rollback log now points operators to both the node profile and DNS cluster state.
- An app install that the server refuses no longer leaves behind the database created for it. When the server's answer is lost, the install is kept as in progress, and it can be uninstalled once the server's time limit for an install has passed.
- The panel now records which domain a parked domain shows, also for existing parked domains, and for parked domains created by a cPanel import or an orphan adoption, where only one site uses their folder. The account API can point a parked domain at another site after it was added, and moving a site to another folder stops its parked domains from following it.

### Fixed

- The panel and app container images now require a BusyBox version patched for CVE-2026-38754.
- Uninstalling an app installed on a subdomain now clears the subdomain's folder instead of its parent domain's.
- A crafted link to a remote image can no longer run scripts in a signed-in webmail session.
- Webmail skips remote images when the sender's server reports an empty, repeated or wildcard image type.
- Webmail now marks a PGP-signed message as verified only when its signature checks out against a trusted key for the sender, and warns otherwise.
- Public suffixes such as co.uk can no longer be added as a domain, so no account can block others from the names under them.
- Interface preferences now have a size limit, so one user can no longer fill the panel database.
- Invalid preference names no longer overwrite other settings.
- Spam subject prefixes now match what the mail server receives, even when shortened.
- A spam subject prefix with hidden control characters can no longer stop spam filtering and DKIM signing for every account on the node.

## [1.5.0] - 2026-12-09

First public release, under the new PH Panel name. Paired with server agent 1.5.0.

### Added

- The panel source code is published on GitHub under the AGPL-3.0 license.

### Changed

- The panel now appears as PH Panel in the browser, desktop apps, installed webmail app and documentation.

### Fixed

- Webmail in the deployment bundle and manager builds with custom binary names now report their release version.

## [1.4.0] - 2026-11-26

Every page of the admin and client panels was reviewed: plainer wording, confirmation before destructive actions, clearer errors and a full Romanian translation. Paired with server agent 1.4.0.

### Changed

- Two-factor authentication can be turned off with a backup code when the authenticator app is lost.
- Webhooks can be edited, paused and re-enabled, every event can be selected, and the delivery log shows the endpoint and time of each delivery.
- Browser tabs and the sidebar show the current page and your brand name, and the admin menu is grouped by task.
- Tables show the number of matching rows and offer a page size, and dropdown filters match the exact value.
- Customers in simple mode can show all features from the menu.
- The cPanel migrations list shows every import, refreshes while one is running, and keeps the open migration in the page address.
- Canceling a cPanel migration asks for confirmation, and going back in the wizard keeps the tested source.
- The cPanel connection test says how much quota is free and how much the backup needs when the source has too little room.
- cPanel archive uploads retry on their own after a dropped connection and show progress in readable sizes.
- The migration result lists what failed first, lets you copy generated passwords, and warns before you close or reload the page while they are on screen.
- Deleting an auto-provisioned node warns that its cloud server is deleted at the provider.
- The create node form asks for name, hostname and IP address, and retrying provisioning shows the new install command at once.
- Agent Updates lists RPM versions, and choosing a channel shows the versions on that channel.
- Edit Reseller can set a new password for the reseller, which signs them out everywhere.
- Owners can move an account to another server from the Accounts list.
- Suspend, delete and plan dialogs name the account and say what stops working, and failed account actions show a plain message.
- The admin and reseller account lists find accounts by username, domain or email, the reseller list shows usernames, and Drift and orphans shows account names.
- Admin and reseller audit logs name who acted and show actions, resource types and roles in plain words.
- Admin audit log rows open in a readable view, and the resource filter lists every recorded type.
- Disabling DNSSEC signing, rolling a key, turning HTTPS off, uninstalling an app, updating WordPress and deleting access rules ask for confirmation first.
- Mail queue actions update the list at once, and the mail queue, nodes and backups tables keep their page across refreshes.
- Backups show the account and server by name, restore and delete dialogs name the account and backup, and failed backups show their error.
- Each backup row links to restoring selected files, databases or mail, and the restore page explains each step.
- Runtime migration lists the accounts that cannot move and why, including accounts blocked after the preview.
- Unknown addresses show a Page not found page and a page that fails to render offers Retry, in both panels.
- Launching a node reports provider errors and shows why provisioning failed.
- Removing a domain warns that its mailboxes, forwarders and subdomains are deleted too, and reports files that could not be deleted.
- A new domain or subdomain gets its own folder by default instead of sharing the main website's folder.
- The nameserver status explains what to change at the registrar.
- Mailbox cleanup and switching mail routing to Remote ask for confirmation and say what is lost.
- Mail filters are checked before saving, with the field to fix highlighted.
- The mailbox password form can generate, show and copy a password.
- Open webmail says when the browser blocked the new tab.
- Changing your password asks for it twice, and revoking a session asks for confirmation.
- Resellers can set the client hostname for their branding, and the Client URL Path field, which had no effect, is gone.
- The reseller plan form no longer shows a self-service restore switch that was never saved.
- Accounts suspended by the provider show the reason.
- Restoring a backup names the backup and says later changes are lost, and restore is unavailable while one is running.
- Importing an SQL file, deploying from Git and deleting a cron job ask for confirmation and name the target.
- Rotating a database password warns that sites using the old password stop working.
- The Databases page shows the host to connect to, in the list and next to a new or rotated password.
- Cron presets read in words, PHP on/off settings are a drop-down, and database engines read MySQL / MariaDB and PostgreSQL.
- Backup downloads show progress, and Git repositories show where they deploy.
- The admin and client panels are fully available in Romanian, with the same term for each thing on every page and the polite form throughout.
- Error messages from the server read as plain sentences in English and Romanian instead of internal codes, including refused account moves, plan deletions and runtime migrations.
- Confirmations on the nodes list and the email pages stay open until the request finishes.
- The Migrations tabs have their own addresses, and each account row links to its restore page.
- After signing in you return to the page you asked for, and a notice says when your session ended.
- The app install form marks required fields and explains refusals in plain words.
- Mailbox suspension options explain what stops working, and spam lists are called Allowed senders and Blocked senders.
- Starting a cPanel migration as a reseller requires choosing a plan.
- The setup checklist names each step as an action.
- Dates, times, sizes, percentages and counts follow the panel language, sizes use the largest fitting unit, and empty table cells show the same placeholder on every page.
- Statuses read in words, and those that need attention show in amber on the DNS, alerts, security, fleet health, node events and connection log pages.
- Empty lists on the alerts, alert channels, security, DNS, connection logs and reports pages look like every other empty list, with a short explanation.
- Labels, buttons and messages use one word per thing on every page (mailbox, website folder, delete, Could not) and sentence case, and short notices no longer end in a period.
- Error messages a customer or reseller can see say server instead of node, and the cPanel import asks for a server.

### Fixed

- Customers see a database connection error when the panel cannot determine the correct host.
- A failed reseller password reset leaves the profile unchanged, and a failed preference save keeps the previous settings.
- Signing in after a session expires returns you to the same section of the page.
- Fleet health, connection counts and filtered lists keep the latest results when requests finish out of order.
- A migration link without a job selection opens the list, and a refused account move shows a plain explanation.
- Typing a two-factor code no longer submits it early, a refused code is cleared instead of resubmitted, and a wrong code in Settings no longer signs you out.
- A short network interruption while the session renews no longer signs you out.
- Language, theme and interface mode chosen by admins and resellers are saved with their user and follow them to other browsers.
- Clicking Continue twice no longer creates two cPanel migrations.
- Error text is readable in dark mode, and the panel loads when the browser blocks site storage.
- Push config on a node sends the configuration and reports the server's error when it fails.
- Saving a node after bootstrap no longer sets it back to provisioning or blanks its address.
- Pages and lists in both panels show an error with Retry when loading fails.
- Creating an account with no reseller or with automatic server selection no longer fails.
- Plans created in the admin area appear in the account and reseller plan pickers.
- Plan, reseller and migration lists and the reseller's plan, account and audit pages show every row, and Node Events lists every node.
- Audit and connection log date filters cover the whole chosen day in local time, in the admin and reseller areas.
- The DNSSEC dialog no longer shows a zone as disabled when its status could not be loaded.
- The Alerts state filter "All" works, the rule filter lists every rule, and the node filter is a list of names.
- Alert channel and silence forms stay open with your input when saving fails.
- Add buttons on the domain page cannot be submitted twice, and its tabs wrap on phones.
- New mailboxes use the plan's default quota instead of a fixed 250 MB that small plans reject.
- Resellers get their own dashboard, can change their profile, email and password in Settings, and can see and end their sessions there.
- Customers in simple mode no longer see the advanced dashboard flash on load, and dashboard tiles open the right page.
- Choosing the System theme follows the device setting at once, and a chosen theme is no longer overridden by it.
- Preferences of one user no longer carry over to the next user who signs in on the same browser.
- Turning a mailbox auto-reply off keeps its saved subject and message.
- When a server cannot be reached, mailbox and log pages show a plain message instead of its address or technical error text.
- A database user can be granted access to MySQL and MariaDB databases alike.
- An alert without a last fired time no longer breaks the Alerts page.
- The admin DNS records table shows priority 0 of a mail record as 0 instead of as missing.
- A domain waiting for DNS is no longer shown in red, and the domain page keeps its rows when a refresh after a change fails.
- Node, mailbox, forwarder, cron job, session, webhook, alert channel, report, database and API token lists keep their rows when a refresh fails and show the error above them.
- Client pages say when plan limits or PHP versions could not be loaded instead of silently hiding them.
- Closing a dialog returns keyboard focus to the button that opened it.
- Going back to a new plan, reseller or account form no longer shows the previous record's values.
- Delete dialogs for apps, runtimes and providers keep the name while closing, and the Add provider dialog no longer reopens with an old error.
- Switching the panel language no longer discards unsaved spam filter changes, and Drift and orphans actions are not blocked while the list reloads.
- Long forms no longer let the whole panel scroll away into a blank area.
- In dark mode, scrollbars and date pickers are dark, and the menu scrollbar stays dark in the light theme.
- List search boxes are wide enough to show their hint text.
- Creating or renaming a plan to a name already in use says so and asks for another name.
- Reseller API clients can distinguish a plan name conflict from a server failure when creating a plan.

## [1.3.1] - 2026-11-24

The current deployment bundle stays available when publishing its replacement is interrupted. Paired with server agent 1.3.1.

### Fixed

- The current deployment bundle stays available when publication of its replacement is interrupted.

## [1.3.0] - 2026-11-21

The Email page now covers every domain, each mailbox gets its own page, and DNS cluster alerts and deletions are more reliable. Paired with server agent 1.3.0.

### Added

- The Email page lists mailboxes and forwarders for all your domains, with a domain filter and search.
- Each mailbox has its own page for storage, cleanup, autoresponder, filters, forwarding, backup, password and deletion.
- Forwarders can be edited in place instead of being deleted and created again.
- Mailbox pages show the server, port and sign-in settings needed to set up a mail app by hand.
- A mailbox quota can be changed after creation, within the plan's limit.
- A mailbox's login, incoming mail and outgoing mail can each be suspended without deleting it.

### Changed

- Per-domain mail settings and the spam filter moved from Settings and the domain page to the Email page.

### Fixed

- A domain stored with uppercase letters no longer stops every nameserver from receiving zone updates.
- Deleted domains no longer interfere with DNS publication or health checks for a live domain with the same name.
- Deleting a domain no longer stays pending on a nameserver because a different zone there conflicts with a hosted zone.
- Pending zone removals on an offline nameserver can wait without holding up changes to the affected account.
- Admins now get an alert when a nameserver stops answering DNS health checks or a new zone never reaches its primary nameserver.
- Admins now get an alert when a nameserver presents a new transfer key, since zone transfers with it fail until the key is approved.

## [1.2.0] - 2026-11-16

Every zone is now served by every fleet nameserver, new nameservers are staged until they hold every zone, and DNS cluster health raises alerts. Paired with server agent 1.2.0.

### Added

- Every zone is now served by every fleet nameserver, copied over authenticated, encrypted transfers.
- New nameservers are staged and go live only after they serve a copy of every zone.
- Changes the DNS cluster cannot follow yet, such as moving accounts or removing nameservers, are refused with an explanation.
- Missing, expired or lagging zone copies, failing nameservers and stalled health checks raise alerts that clear after recovery.
- Node pages show DNS cluster readiness, transfer key approval and zone copy health.
- Re-adding a deleted zone or moving its account waits until every nameserver confirms its removal; restoring it waits for its primary.

### Changed

- The admin DNS page shows a stored five-minute health sample of the zones the panel manages and no longer offers promotion; unmanaged zones can still be promoted through the API.

### Fixed

- Domains, mailboxes and other items added or changed while a node's agent was offline now reach the node when the agent is back, without Push Config.
- Domain names too long to serve are refused with a clear error instead of a misleading conflict.

## [1.1.0] - 2026-11-14

Zones publish the panel's own nameservers, customers see which nameservers to set and whether each domain points there, and nodes can be DNS-only. Paired with server agent 1.1.0.

### Added

- Nodes can be marked DNS-only and given an IPv6 address; DNS-only nodes never receive accounts.
- Admins can set the panel's published nameservers and apply them to every zone, with a check that each server serves the new names.
- Customers now see which nameservers to set at their registrar and whether each domain already points there.
- The admin dashboard warns while no published nameservers are set, since DNS zones are not created until they are.
- Domains added before the nameservers were set get their DNS zone and default records once an admin saves the nameservers.

### Changed

- The zone's own nameserver and SOA records are now managed by the panel and can no longer be edited by customers.
- New DNS zones are not created until an admin sets the published nameservers; an upgraded install gets them filled in once from its DNS nodes when possible.
- DNS zones stay served for 14 days when their primary nameserver cannot be reached, up from 7.
- DNS zone import now replaces the zone's records all at once or not at all, and lists the lines it skipped.

### Fixed

- The version in the footer no longer shows a doubled "v" on release builds.

## [1.0.0] - 2026-11-12

First stable release of PHPanel, paired with server agent 1.0.0.

## [1.0.0-rc.3] - 2026-11-12

Third release candidate of PHPanel, paired with server agent 1.0.0-rc.3.

## [1.0.0-rc.2] - 2026-11-12

Second release candidate of PHPanel, paired with server agent 1.0.0-rc.2.

## [1.0.0-rc.1] - 2026-11-11

First release candidate of PHPanel, paired with server agent 1.0.0-rc.1.
