# RFC reference set

Local copies of the standards the daemon implements, so tests and citations can
be verified against source instead of memory. Section numbers in test comments
should be checked against these files.

| RFC | Title | Governs (package / behavior) |
|---|---|---|
| rfc5116-aead | An Interface and Algorithms for AEAD | `internal/secret` (AES-GCM seal/open semantics) |
| rfc5321-smtp | Simple Mail Transfer Protocol | `internal/smtp`, sendmail (envelope, MAIL/RCPT) |
| rfc5322-imf | Internet Message Format | sendmail (headers, Bcc §3.6.3), email parsing |
| rfc4954-smtp-auth | SMTP Service Extension for Authentication | `internal/smtp` (AUTH PLAIN) |
| rfc3207-starttls | SMTP Service Extension for Secure SMTP over TLS | `internal/smtp` (STARTTLS) |
| rfc3501-imap4rev1 | IMAP4rev1 | `internal/imap`, eas IMAP layer |
| rfc9051-imap4rev2 | IMAP4rev2 | `internal/imap` (CapIMAP4rev2) |
| rfc2177-imap-idle | IMAP4 IDLE command | `internal/imap` monitor (IDLE mode) |
| rfc5465-imap-notify | IMAP NOTIFY extension | `internal/imap` monitor (NOTIFY mode) |
| rfc6154-imap-special-use | IMAP LIST SPECIAL-USE | `foldersync` folder typing; imapmemserver |
| rfc6203-imap-search-fuzzy | IMAP SEARCH=FUZZY | `eas` search relevancy (unimplemented in mock) |
| rfc5788-imap-keywords | IMAP4 Keywords registry | smartreply/forward (`$Forwarded`, `\Answered`) |
| rfc4791-caldav | Calendaring Extensions to WebDAV (CalDAV) | `internal/dav` (calDAV) |
| rfc6352-carddav | vCard Extensions to WebDAV (CardDAV) | `internal/dav` (cardDAV) |
| rfc4918-webdav | HTTP Extensions for Web Distributed Authoring | `internal/dav` (PROPFIND/REPORT/PUT) |
| rfc5545-icalendar | iCalendar | calendar/tasks (VEVENT/VTODO encode) |
| rfc6350-vcard4 | vCard 4.0 | contacts (vCard encode) |
| rfc2426-vcard3 | vCard 3.0 | contacts (daemon emits 3.0) |
| rfc2045-mime1 | MIME Part 1: Format of Message Bodies | email/attachment parsing |
| rfc2046-mime2 | MIME Part 2: Media Types | multipart parsing |
| rfc2047-mime3 | MIME Part 3: Header Extensions | RFC 2047 encoded-word subjects |
| rfc4648-base64 | Base16/32/64 Encodings | wbxml opaque, ASHTTP base64 query, attachments |
| rfc9110-http-semantics | HTTP Semantics | transport status codes, methods |
| rfc7235-http-auth | HTTP/1.1 Authentication | OPTIONS 401 / WWW-Authenticate |

Microsoft Open Specifications (EAS) live in `../Exchange_ActiveSync_Documentation/`
(`[MS-ASWBXML]`, `[MS-ASHTTP]`, `[MS-ASCMD]`, `[MS-ASCAL]`, `[MS-ASEMAIL]`,
`[MS-ASTASK]`, `[MS-ASCNTC]`, `[MS-ASNOTE]`, `[MS-ASPROV]`, `[MS-ASDTYPE]`, etc.).
WBXML 1.3 (WAP-192) is referenced by `[MS-ASWBXML]` but not an RFC.
