package eas

import (
	"context"
	"strconv"

	"imap-activesync/internal/eas/wbxml"
)

// Settings status values ([MS-ASCMD] 2.2.3.177.15).
const (
	settingsStatusSuccess  = 1
	settingsStatusProtocol = 2
)

// handleSettings serves the Settings command ([MS-ASCMD] 2.2.1.18). A request
// may carry several operations; each gets its own status block. Supported:
// DeviceInformation Set (ack), UserInformation Get (the account's SMTP
// address), and Oof (Get → disabled; Set → ack — OOF has no plain-IMAP backing).
func (s *Server) handleSettings(_ context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagSettingsSettings {
		return settingsTopStatus(settingsStatusProtocol), nil
	}
	resp := wbxml.Node(wbxml.TagSettingsSettings,
		wbxml.Text(wbxml.TagSettingsStatus, strconv.Itoa(settingsStatusSuccess)),
	)
	for _, child := range root.Children {
		switch child.Tag {
		case wbxml.TagSettingsDeviceInformation:
			resp.Append(wbxml.Node(wbxml.TagSettingsDeviceInformation,
				wbxml.Node(wbxml.TagSettingsSet,
					wbxml.Text(wbxml.TagSettingsStatus, strconv.Itoa(settingsStatusSuccess)),
				)))
		case wbxml.TagSettingsUserInformation:
			resp.Append(s.userInformationResponse(req))
		case wbxml.TagSettingsOof:
			resp.Append(oofResponse(child))
		case wbxml.TagSettingsDevicePassword:
			// DevicePassword has no IMAP backing; soft-ack with Status 1 (no-op
			// success) rather than Status 2 (protocol error) to avoid clients
			// treating it as a hard failure — Z-Push does the same.
			resp.Append(wbxml.Node(wbxml.TagSettingsDevicePassword,
				wbxml.Node(wbxml.TagSettingsSet,
					wbxml.Text(wbxml.TagSettingsStatus, strconv.Itoa(settingsStatusSuccess)),
				)))
		default:
			// An operation this bridge doesn't implement (e.g. DevicePassword,
			// RightsManagementInformation) is reported per-operation as a protocol
			// error rather than silently dropped — a missing response block would
			// read to the client as an unacknowledged success ([MS-ASCMD]
			// 2.2.3.177.15, per-property Status scope).
			req.Log.Notice("settings: unsupported operation", "operation", child.Tag.Name())
			resp.Append(wbxml.Node(child.Tag,
				wbxml.Text(wbxml.TagSettingsStatus, strconv.Itoa(settingsStatusProtocol)),
			))
		}
	}
	return resp, nil
}

// userInformationResponse reports the account's primary SMTP address.
func (s *Server) userInformationResponse(req *Request) *wbxml.Element {
	return wbxml.Node(wbxml.TagSettingsUserInformation,
		wbxml.Text(wbxml.TagSettingsStatus, strconv.Itoa(settingsStatusSuccess)),
		wbxml.Node(wbxml.TagSettingsGet,
			wbxml.Node(wbxml.TagSettingsEmailAddresses,
				wbxml.Text(wbxml.TagSettingsSMTPAddress, req.Account.Login),
			)),
	)
}

// oofResponse acks an Oof operation. A Get reports OofState 0 (disabled); a Set
// is acknowledged but not applied (no plain-IMAP OOF mechanism).
func oofResponse(oof *wbxml.Element) *wbxml.Element {
	r := wbxml.Node(wbxml.TagSettingsOof,
		wbxml.Text(wbxml.TagSettingsStatus, strconv.Itoa(settingsStatusSuccess)),
	)
	if oof.Child(wbxml.TagSettingsGet) != nil {
		r.Append(wbxml.Node(wbxml.TagSettingsGet,
			wbxml.Text(wbxml.TagSettingsOofState, "0"),
		))
	}
	return r
}

func settingsTopStatus(code int) *wbxml.Element {
	return wbxml.Node(wbxml.TagSettingsSettings,
		wbxml.Text(wbxml.TagSettingsStatus, strconv.Itoa(code)),
	)
}
