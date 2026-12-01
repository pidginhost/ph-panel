# Phase 5 CardDAV client evidence

This directory captures live-client interop runs against the CardDAV
surface. Each evidence file is a short text log produced by an
operator on a real device. Phase 5 ships with end-to-end Go tests
against the same server-side wire library
(`github.com/emersion/go-webdav`) that live clients drive, so these
captures are operator-side acceptance, not a CI gate.

## Capture template

Name the file `<client>-<version>-<yyyy-mm-dd>.txt` and include:

1. Server: `https://<webmail-origin>` and the principal URL the client
   landed on.
2. Client: name + version + OS.
3. Account: mailbox address (no password).
4. Verb log: each DAV verb the client issued during the capture
   (`PROPFIND`, `REPORT`, `PUT`, `GET`, `DELETE`) with the response
   status. Curl is the simplest way to confirm; mitmproxy or
   Charles work too.
5. Round-trip: count of address books seen, count of vCards
   imported, count of vCards written from the client.
6. Any deviation: error toasts, partial syncs, retry storms, etc.

## Target matrix

| Client            | OS                | Status |
|-------------------|-------------------|--------|
| Apple Contacts    | macOS 15 / iOS 18 | TBD    |
| Thunderbird       | 128 ESR           | TBD    |
| DAVx5             | Android 14        | TBD    |

Replace `TBD` with the evidence file name once a run is captured.
