package eas

import (
	"strconv"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/eas/wire"
	"imap-activesync/internal/store"
)

// Provisioning-required status values ([MS-ASCMD] §2.2.2). This daemon is EAS
// 16.1-only, so the in-band Status form (not the legacy HTTP 449) always applies.
const (
	statusDeviceNotProvisioned = 142 // no valid policy key presented; provision first
	statusInvalidPolicyKey     = 144 // the presented policy key is stale/wrong
)

// requiresProvisioning reports whether a command is gated behind a valid policy
// key. Provision itself is exempt (it is how a device obtains the key).
func requiresProvisioning(command string) bool {
	return command != "Provision"
}

// provisioningStatus validates the request's policy key against the
// server-issued key for the account. It returns 0 when the key is valid, or the
// [MS-ASCMD] status the device must act on: 142 (not provisioned) or 144 (the
// presented key is stale/invalid).
func (s *Server) provisioningStatus(ref store.AccountRef, req *wire.Request) int {
	acc, ok, err := s.store.GetAccount(ref)
	if err != nil || !ok || acc.PolicyKey == 0 {
		return statusDeviceNotProvisioned
	}
	if !req.HasPolicyKey || req.PolicyKey == 0 {
		return statusDeviceNotProvisioned
	}
	if req.PolicyKey != acc.PolicyKey {
		return statusInvalidPolicyKey
	}
	return 0
}

// provisioningResponse builds the in-band response carrying a provisioning status
// for the attempted command, in that command's own Status element so the device
// recognizes it and re-provisions.
func provisioningResponse(command string, status int) *wbxml.Element {
	switch command {
	case "FolderSync":
		return folderSyncStatus(status)
	case "FolderCreate":
		return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, status, "", "")
	case "FolderUpdate":
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, status, "", "")
	case "FolderDelete":
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, status, "", "")
	case "Sync":
		return syncGlobalStatus(status)
	case "Ping":
		return pingStatus(status)
	case "GetItemEstimate":
		return gieResponse(status, "", 0)
	case "ItemOperations":
		return wbxml.Node(wbxml.TagItemOperationsItemOperations,
			wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(status)))
	case "Settings":
		return settingsTopStatus(status)
	case "Search":
		return wbxml.Node(wbxml.TagSearchSearch,
			wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(status)))
	case "SendMail":
		return composeStatus(wbxml.TagComposeMailSendMail, status)
	case "SmartReply":
		return composeStatus(wbxml.TagComposeMailSmartReply, status)
	case "SmartForward":
		return composeStatus(wbxml.TagComposeMailSmartForward, status)
	case "MoveItems":
		return wbxml.Node(wbxml.TagMoveMoveItems,
			wbxml.Text(wbxml.TagMoveStatus, strconv.Itoa(status)))
	case "MeetingResponse":
		return wbxml.Node(wbxml.TagMeetingResponseMeetingResponse,
			wbxml.Text(wbxml.TagMeetingResponseStatus, strconv.Itoa(status)))
	case "Find":
		return wbxml.Node(wbxml.TagFindFind,
			wbxml.Text(wbxml.TagFindStatus, strconv.Itoa(status)))
	case "ResolveRecipients":
		return wbxml.Node(wbxml.TagResolveRecipientsResolveRecipients,
			wbxml.Text(wbxml.TagResolveRecipientsStatus, strconv.Itoa(status)))
	default:
		// Every registered gated command is covered above; fall back to a
		// FolderSync-shaped status so a future command still signals provisioning.
		return folderSyncStatus(status)
	}
}
