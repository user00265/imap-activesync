module imap-activesync

go 1.26

require (
	github.com/emersion/go-ical v0.0.0-20250609112844-439c63cef608
	github.com/emersion/go-message v0.18.2
	github.com/emersion/go-vcard v0.0.0-20260618161152-d854b7e0e2d3
	github.com/emersion/go-webdav v0.7.0
	github.com/teambition/rrule-go v1.8.2
	go.etcd.io/bbolt v1.5.0
	go.yaml.in/yaml/v3 v3.0.4
	golang.org/x/net v0.57.0
)

require (
	github.com/emersion/go-sasl v0.0.0-20241020182733-b788ff22d5a6 // indirect
	golang.org/x/text v0.40.0 // indirect
)

require (
	github.com/emersion/go-imap/v2 v2.0.0-beta.8.0.20260412141702-3fda9fc0aafa
	golang.org/x/sys v0.47.0 // indirect
)

replace github.com/emersion/go-imap/v2 => ./third_party/go-imap-v2
