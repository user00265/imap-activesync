# Local fork of go-imap/v2

Vendored from `github.com/emersion/go-imap/v2` at upstream `v2` commit
`f882fa52492f` (2026-12-27, post `v2.0.0-beta.10`). Wired into the parent module
via a `replace` directive in `../../go.mod`.

## Why fork

Upstream's RFC 5465 NOTIFY command encoder (`imapclient/notify.go`) emits two
syntactically invalid forms that conforming servers reject. The fixes:

1. **STATUS indicator.** ABNF: `notify-set = "SET" [status-indicator] SP
   event-groups`, `status-indicator = SP "STATUS"`. STATUS is a bare atom after
   `SET`. Upstream wrapped it in a parenthesized list (`SET (STATUS)`); fixed to
   `SET STATUS`.

2. **`MAILBOXES` selector keyword.** ABNF: `filter-mailboxes-other = … /
   ("subtree" SP one-or-more-mailbox) / ("mailboxes" SP one-or-more-mailbox)`.
   An explicit mailbox list is introduced by a required `SUBTREE` or `MAILBOXES`
   keyword. Upstream emitted `SUBTREE` but dropped `MAILBOXES`, producing
   `((mbox…) (events))`; fixed to `(MAILBOXES (mbox…) (events))`.

Both fixes are in `imapclient/notify.go` (marked `FORK PATCH`); the expectations
in `imapclient/notify_encode_test.go` were updated to the RFC-correct output and
the encode test passes.

## RFC 6203 SEARCH=FUZZY

Upstream has no typed support for the `SEARCH=FUZZY` extension. Added:

- `imap` package (`search.go`): `SearchCriteria.Fuzzy`, `SearchOptions.ReturnRelevancy`,
  `SearchData.Relevancy` (and `And()` ORs the `Fuzzy` flag).
- Client (`imapclient/search.go`): the `Body`/`Text` keys are emitted with the
  `FUZZY` modifier when `Fuzzy` is set; `RELEVANCY` is added to the `RETURN` list;
  the ESEARCH reader parses `RELEVANCY (n …)` into `SearchData.Relevancy`.
- Server (`imapserver/search.go`): parses the `FUZZY` key-modifier (flags the
  criteria, then reads the modified key) and accepts the `RELEVANCY` return option.

The daemon sends FUZZY + RELEVANCY only when the backend advertises `SEARCH=FUZZY`,
and orders results by descending relevancy when scores are returned.

## RFC 7162 CONDSTORE / QRESYNC

Added client and in-memory server support for CONDSTORE / QRESYNC used by the
daemon's incremental sync engine and black-box conformance tests:

- `fetch.go`, `imapclient/client.go`, `imapclient/enable.go`, `imapclient/expunge.go`,
  `imapclient/fetch.go`: `ENABLE QRESYNC`, `FETCH ... (CHANGEDSINCE ... VANISHED)`,
  and `VANISHED` response parsing.
- `imapserver/capability.go`, `imapserver/enable.go`, `imapserver/fetch.go`,
  `imapserver/select.go`, and `imapserver/imapmemserver/{mailbox,message,user}.go`:
  server-side `CONDSTORE`/`QRESYNC`, `HIGHESTMODSEQ`, `CHANGEDSINCE`, and `VANISHED`.

Regenerate/refresh this fork by re-vendoring upstream and re-applying the
`FORK PATCH` edits (NOTIFY + SEARCH=FUZZY + CONDSTORE/QRESYNC).
