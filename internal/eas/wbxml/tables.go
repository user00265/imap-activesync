// Code generated from [MS-ASWBXML] v20250520. DO NOT EDIT.
//
// Source: docs/Exchange_ActiveSync_Documentation/[MS-ASWBXML].pdf,
// text-extracted and parsed by tools/genwbxml/genwbxml.py. Each EAS
// WBXML code page and its tag tokens are reproduced verbatim from the
// spec's code-page tables. Regenerate rather than hand-editing.

package wbxml

// Tag identifies an EAS WBXML element: the high byte is the code page,
// the low byte is the tag token within that page.
type Tag uint16

// Page returns the code page (namespace) the tag belongs to.
func (t Tag) Page() byte { return byte(t >> 8) }

// Token returns the tag token within its code page.
func (t Tag) Token() byte { return byte(t) }

// Name returns the spec tag name, or "" if unknown.
func (t Tag) Name() string { return tagNames[t] }

const (
	// Code page 0: AirSync.
	TagAirSyncSync              Tag = 0x0005
	TagAirSyncResponses         Tag = 0x0006
	TagAirSyncAdd               Tag = 0x0007
	TagAirSyncChange            Tag = 0x0008
	TagAirSyncDelete            Tag = 0x0009
	TagAirSyncFetch             Tag = 0x000A
	TagAirSyncSyncKey           Tag = 0x000B
	TagAirSyncClientId          Tag = 0x000C
	TagAirSyncServerId          Tag = 0x000D
	TagAirSyncStatus            Tag = 0x000E
	TagAirSyncCollection        Tag = 0x000F
	TagAirSyncClass             Tag = 0x0010
	TagAirSyncCollectionId      Tag = 0x0012
	TagAirSyncGetChanges        Tag = 0x0013
	TagAirSyncMoreAvailable     Tag = 0x0014
	TagAirSyncWindowSize        Tag = 0x0015
	TagAirSyncCommands          Tag = 0x0016
	TagAirSyncOptions           Tag = 0x0017
	TagAirSyncFilterType        Tag = 0x0018
	TagAirSyncTruncation        Tag = 0x0019
	TagAirSyncConflict          Tag = 0x001B
	TagAirSyncCollections       Tag = 0x001C
	TagAirSyncApplicationData   Tag = 0x001D
	TagAirSyncDeletesAsMoves    Tag = 0x001E
	TagAirSyncSupported         Tag = 0x0020
	TagAirSyncSoftDelete        Tag = 0x0021
	TagAirSyncMIMESupport       Tag = 0x0022
	TagAirSyncMIMETruncation    Tag = 0x0023
	TagAirSyncWait              Tag = 0x0024
	TagAirSyncLimit             Tag = 0x0025
	TagAirSyncPartial           Tag = 0x0026
	TagAirSyncConversationMode  Tag = 0x0027
	TagAirSyncMaxItems          Tag = 0x0028
	TagAirSyncHeartbeatInterval Tag = 0x0029

	// Code page 1: Contacts.
	TagContactsAnniversary               Tag = 0x0105
	TagContactsAssistantName             Tag = 0x0106
	TagContactsAssistantPhoneNumber      Tag = 0x0107
	TagContactsBirthday                  Tag = 0x0108
	TagContactsBody                      Tag = 0x0109
	TagContactsBodySize                  Tag = 0x010A
	TagContactsBodyTruncated             Tag = 0x010B
	TagContactsBusiness2PhoneNumber      Tag = 0x010C
	TagContactsBusinessAddressCity       Tag = 0x010D
	TagContactsBusinessAddressCountry    Tag = 0x010E
	TagContactsBusinessAddressPostalCode Tag = 0x010F
	TagContactsBusinessAddressState      Tag = 0x0110
	TagContactsBusinessAddressStreet     Tag = 0x0111
	TagContactsBusinessFaxNumber         Tag = 0x0112
	TagContactsBusinessPhoneNumber       Tag = 0x0113
	TagContactsCarPhoneNumber            Tag = 0x0114
	TagContactsCategories                Tag = 0x0115
	TagContactsCategory                  Tag = 0x0116
	TagContactsChildren                  Tag = 0x0117
	TagContactsChild                     Tag = 0x0118
	TagContactsCompanyName               Tag = 0x0119
	TagContactsDepartment                Tag = 0x011A
	TagContactsEmail1Address             Tag = 0x011B
	TagContactsEmail2Address             Tag = 0x011C
	TagContactsEmail3Address             Tag = 0x011D
	TagContactsFileAs                    Tag = 0x011E
	TagContactsFirstName                 Tag = 0x011F
	TagContactsHome2PhoneNumber          Tag = 0x0120
	TagContactsHomeAddressCity           Tag = 0x0121
	TagContactsHomeAddressCountry        Tag = 0x0122
	TagContactsHomeAddressPostalCode     Tag = 0x0123
	TagContactsHomeAddressState          Tag = 0x0124
	TagContactsHomeAddressStreet         Tag = 0x0125
	TagContactsHomeFaxNumber             Tag = 0x0126
	TagContactsHomePhoneNumber           Tag = 0x0127
	TagContactsJobTitle                  Tag = 0x0128
	TagContactsLastName                  Tag = 0x0129
	TagContactsMiddleName                Tag = 0x012A
	TagContactsMobilePhoneNumber         Tag = 0x012B
	TagContactsOfficeLocation            Tag = 0x012C
	TagContactsOtherAddressCity          Tag = 0x012D
	TagContactsOtherAddressCountry       Tag = 0x012E
	TagContactsOtherAddressPostalCode    Tag = 0x012F
	TagContactsOtherAddressState         Tag = 0x0130
	TagContactsOtherAddressStreet        Tag = 0x0131
	TagContactsPagerNumber               Tag = 0x0132
	TagContactsRadioPhoneNumber          Tag = 0x0133
	TagContactsSpouse                    Tag = 0x0134
	TagContactsSuffix                    Tag = 0x0135
	TagContactsTitle                     Tag = 0x0136
	TagContactsWebPage                   Tag = 0x0137
	TagContactsYomiCompanyName           Tag = 0x0138
	TagContactsYomiFirstName             Tag = 0x0139
	TagContactsYomiLastName              Tag = 0x013A
	TagContactsPicture                   Tag = 0x013C
	TagContactsAlias                     Tag = 0x013D
	TagContactsWeightedRank              Tag = 0x013E

	// Code page 2: Email.
	TagEmailAttachment              Tag = 0x0205
	TagEmailAttachments             Tag = 0x0206
	TagEmailAttName                 Tag = 0x0207
	TagEmailAttSize                 Tag = 0x0208
	TagEmailAtt0id                  Tag = 0x0209
	TagEmailAttMethod               Tag = 0x020A
	TagEmailBody                    Tag = 0x020C
	TagEmailBodySize                Tag = 0x020D
	TagEmailBodyTruncated           Tag = 0x020E
	TagEmailDateReceived            Tag = 0x020F
	TagEmailDisplayName             Tag = 0x0210
	TagEmailDisplayTo               Tag = 0x0211
	TagEmailImportance              Tag = 0x0212
	TagEmailMessageClass            Tag = 0x0213
	TagEmailSubject                 Tag = 0x0214
	TagEmailRead                    Tag = 0x0215
	TagEmailTo                      Tag = 0x0216
	TagEmailCc                      Tag = 0x0217
	TagEmailFrom                    Tag = 0x0218
	TagEmailReplyTo                 Tag = 0x0219
	TagEmailAllDayEvent             Tag = 0x021A
	TagEmailCategories              Tag = 0x021B
	TagEmailCategory                Tag = 0x021C
	TagEmailDtStamp                 Tag = 0x021D
	TagEmailEndTime                 Tag = 0x021E
	TagEmailInstanceType            Tag = 0x021F
	TagEmailBusyStatus              Tag = 0x0220
	TagEmailLocation                Tag = 0x0221
	TagEmailMeetingRequest          Tag = 0x0222
	TagEmailOrganizer               Tag = 0x0223
	TagEmailRecurrenceId            Tag = 0x0224
	TagEmailReminder                Tag = 0x0225
	TagEmailResponseRequested       Tag = 0x0226
	TagEmailRecurrences             Tag = 0x0227
	TagEmailRecurrence              Tag = 0x0228
	TagEmailType                    Tag = 0x0229
	TagEmailUntil                   Tag = 0x022A
	TagEmailOccurrences             Tag = 0x022B
	TagEmailInterval                Tag = 0x022C
	TagEmailDayOfWeek               Tag = 0x022D
	TagEmailDayOfMonth              Tag = 0x022E
	TagEmailWeekOfMonth             Tag = 0x022F
	TagEmailMonthOfYear             Tag = 0x0230
	TagEmailStartTime               Tag = 0x0231
	TagEmailSensitivity             Tag = 0x0232
	TagEmailTimeZone                Tag = 0x0233
	TagEmailGlobalObjId             Tag = 0x0234
	TagEmailThreadTopic             Tag = 0x0235
	TagEmailMIMEData                Tag = 0x0236
	TagEmailMIMETruncated           Tag = 0x0237
	TagEmailMIMESize                Tag = 0x0238
	TagEmailInternetCPID            Tag = 0x0239
	TagEmailFlag                    Tag = 0x023A
	TagEmailStatus                  Tag = 0x023B
	TagEmailContentClass            Tag = 0x023C
	TagEmailFlagType                Tag = 0x023D
	TagEmailCompleteTime            Tag = 0x023E
	TagEmailDisallowNewTimeProposal Tag = 0x023F

	// Code page 3: AirNotify (no tags in use).

	// Code page 4: Calendar.
	TagCalendarTimezone                  Tag = 0x0405
	TagCalendarAllDayEvent               Tag = 0x0406
	TagCalendarAttendees                 Tag = 0x0407
	TagCalendarAttendee                  Tag = 0x0408
	TagCalendarEmail                     Tag = 0x0409
	TagCalendarName                      Tag = 0x040A
	TagCalendarBody                      Tag = 0x040B
	TagCalendarBodyTruncated             Tag = 0x040C
	TagCalendarBusyStatus                Tag = 0x040D
	TagCalendarCategories                Tag = 0x040E
	TagCalendarCategory                  Tag = 0x040F
	TagCalendarDtStamp                   Tag = 0x0411
	TagCalendarEndTime                   Tag = 0x0412
	TagCalendarException                 Tag = 0x0413
	TagCalendarExceptions                Tag = 0x0414
	TagCalendarDeleted                   Tag = 0x0415
	TagCalendarExceptionStartTime        Tag = 0x0416
	TagCalendarLocation                  Tag = 0x0417
	TagCalendarMeetingStatus             Tag = 0x0418
	TagCalendarOrganizerEmail            Tag = 0x0419
	TagCalendarOrganizerName             Tag = 0x041A
	TagCalendarRecurrence                Tag = 0x041B
	TagCalendarType                      Tag = 0x041C
	TagCalendarUntil                     Tag = 0x041D
	TagCalendarOccurrences               Tag = 0x041E
	TagCalendarInterval                  Tag = 0x041F
	TagCalendarDayOfWeek                 Tag = 0x0420
	TagCalendarDayOfMonth                Tag = 0x0421
	TagCalendarWeekOfMonth               Tag = 0x0422
	TagCalendarMonthOfYear               Tag = 0x0423
	TagCalendarReminder                  Tag = 0x0424
	TagCalendarSensitivity               Tag = 0x0425
	TagCalendarSubject                   Tag = 0x0426
	TagCalendarStartTime                 Tag = 0x0427
	TagCalendarUID                       Tag = 0x0428
	TagCalendarAttendeeStatus            Tag = 0x0429
	TagCalendarAttendeeType              Tag = 0x042A
	TagCalendarDisallowNewTimeProposal   Tag = 0x0433
	TagCalendarResponseRequested         Tag = 0x0434
	TagCalendarAppointmentReplyTime      Tag = 0x0435
	TagCalendarResponseType              Tag = 0x0436
	TagCalendarCalendarType              Tag = 0x0437
	TagCalendarIsLeapMonth               Tag = 0x0438
	TagCalendarFirstDayOfWeek            Tag = 0x0439
	TagCalendarOnlineMeetingConfLink     Tag = 0x043A
	TagCalendarOnlineMeetingExternalLink Tag = 0x043B
	TagCalendarClientUid                 Tag = 0x043C

	// Code page 5: Move.
	TagMoveMoveItems Tag = 0x0505
	TagMoveMove      Tag = 0x0506
	TagMoveSrcMsgId  Tag = 0x0507
	TagMoveSrcFldId  Tag = 0x0508
	TagMoveDstFldId  Tag = 0x0509
	TagMoveResponse  Tag = 0x050A
	TagMoveStatus    Tag = 0x050B
	TagMoveDstMsgId  Tag = 0x050C

	// Code page 6: GetItemEstimate.
	TagGetItemEstimateGetItemEstimate Tag = 0x0605
	TagGetItemEstimateCollections     Tag = 0x0607
	TagGetItemEstimateCollection      Tag = 0x0608
	TagGetItemEstimateClass           Tag = 0x0609
	TagGetItemEstimateCollectionId    Tag = 0x060A
	TagGetItemEstimateEstimate        Tag = 0x060C
	TagGetItemEstimateResponse        Tag = 0x060D
	TagGetItemEstimateStatus          Tag = 0x060E

	// Code page 7: FolderHierarchy.
	TagFolderHierarchyFolders      Tag = 0x0705
	TagFolderHierarchyFolder       Tag = 0x0706
	TagFolderHierarchyDisplayName  Tag = 0x0707
	TagFolderHierarchyServerId     Tag = 0x0708
	TagFolderHierarchyParentId     Tag = 0x0709
	TagFolderHierarchyType         Tag = 0x070A
	TagFolderHierarchyStatus       Tag = 0x070C
	TagFolderHierarchyChanges      Tag = 0x070E
	TagFolderHierarchyAdd          Tag = 0x070F
	TagFolderHierarchyDelete       Tag = 0x0710
	TagFolderHierarchyUpdate       Tag = 0x0711
	TagFolderHierarchySyncKey      Tag = 0x0712
	TagFolderHierarchyFolderCreate Tag = 0x0713
	TagFolderHierarchyFolderDelete Tag = 0x0714
	TagFolderHierarchyFolderUpdate Tag = 0x0715
	TagFolderHierarchyFolderSync   Tag = 0x0716
	TagFolderHierarchyCount        Tag = 0x0717

	// Code page 8: MeetingResponse.
	TagMeetingResponseCalendarId        Tag = 0x0805
	TagMeetingResponseCollectionId      Tag = 0x0806
	TagMeetingResponseMeetingResponse   Tag = 0x0807
	TagMeetingResponseRequestId         Tag = 0x0808
	TagMeetingResponseRequest           Tag = 0x0809
	TagMeetingResponseResult            Tag = 0x080A
	TagMeetingResponseStatus            Tag = 0x080B
	TagMeetingResponseUserResponse      Tag = 0x080C
	TagMeetingResponseInstanceId        Tag = 0x080E
	TagMeetingResponseProposedStartTime Tag = 0x0810
	TagMeetingResponseProposedEndTime   Tag = 0x0811
	TagMeetingResponseSendResponse      Tag = 0x0812

	// Code page 9: Tasks.
	TagTasksBody           Tag = 0x0905
	TagTasksBodySize       Tag = 0x0906
	TagTasksBodyTruncated  Tag = 0x0907
	TagTasksCategories     Tag = 0x0908
	TagTasksCategory       Tag = 0x0909
	TagTasksComplete       Tag = 0x090A
	TagTasksDateCompleted  Tag = 0x090B
	TagTasksDueDate        Tag = 0x090C
	TagTasksUtcDueDate     Tag = 0x090D
	TagTasksImportance     Tag = 0x090E
	TagTasksRecurrence     Tag = 0x090F
	TagTasksType           Tag = 0x0910
	TagTasksStart          Tag = 0x0911
	TagTasksUntil          Tag = 0x0912
	TagTasksOccurrences    Tag = 0x0913
	TagTasksInterval       Tag = 0x0914
	TagTasksDayOfMonth     Tag = 0x0915
	TagTasksDayOfWeek      Tag = 0x0916
	TagTasksWeekOfMonth    Tag = 0x0917
	TagTasksMonthOfYear    Tag = 0x0918
	TagTasksRegenerate     Tag = 0x0919
	TagTasksDeadOccur      Tag = 0x091A
	TagTasksReminderSet    Tag = 0x091B
	TagTasksReminderTime   Tag = 0x091C
	TagTasksSensitivity    Tag = 0x091D
	TagTasksStartDate      Tag = 0x091E
	TagTasksUtcStartDate   Tag = 0x091F
	TagTasksSubject        Tag = 0x0920
	TagTasksOrdinalDate    Tag = 0x0922
	TagTasksSubOrdinalDate Tag = 0x0923
	TagTasksCalendarType   Tag = 0x0924
	TagTasksIsLeapMonth    Tag = 0x0925
	TagTasksFirstDayOfWeek Tag = 0x0926

	// Code page 10: ResolveRecipients.
	TagResolveRecipientsResolveRecipients      Tag = 0x0A05
	TagResolveRecipientsResponse               Tag = 0x0A06
	TagResolveRecipientsStatus                 Tag = 0x0A07
	TagResolveRecipientsType                   Tag = 0x0A08
	TagResolveRecipientsRecipient              Tag = 0x0A09
	TagResolveRecipientsDisplayName            Tag = 0x0A0A
	TagResolveRecipientsEmailAddress           Tag = 0x0A0B
	TagResolveRecipientsCertificates           Tag = 0x0A0C
	TagResolveRecipientsCertificate            Tag = 0x0A0D
	TagResolveRecipientsMiniCertificate        Tag = 0x0A0E
	TagResolveRecipientsOptions                Tag = 0x0A0F
	TagResolveRecipientsTo                     Tag = 0x0A10
	TagResolveRecipientsCertificateRetrieval   Tag = 0x0A11
	TagResolveRecipientsRecipientCount         Tag = 0x0A12
	TagResolveRecipientsMaxCertificates        Tag = 0x0A13
	TagResolveRecipientsMaxAmbiguousRecipients Tag = 0x0A14
	TagResolveRecipientsCertificateCount       Tag = 0x0A15
	TagResolveRecipientsAvailability           Tag = 0x0A16
	TagResolveRecipientsStartTime              Tag = 0x0A17
	TagResolveRecipientsEndTime                Tag = 0x0A18
	TagResolveRecipientsMergedFreeBusy         Tag = 0x0A19
	TagResolveRecipientsPicture                Tag = 0x0A1A
	TagResolveRecipientsMaxSize                Tag = 0x0A1B
	TagResolveRecipientsData                   Tag = 0x0A1C
	TagResolveRecipientsMaxPictures            Tag = 0x0A1D

	// Code page 11: ValidateCert.
	TagValidateCertValidateCert     Tag = 0x0B05
	TagValidateCertCertificates     Tag = 0x0B06
	TagValidateCertCertificate      Tag = 0x0B07
	TagValidateCertCertificateChain Tag = 0x0B08
	TagValidateCertCheckCRL         Tag = 0x0B09
	TagValidateCertStatus           Tag = 0x0B0A

	// Code page 12: Contacts2.
	TagContacts2CustomerId       Tag = 0x0C05
	TagContacts2GovernmentId     Tag = 0x0C06
	TagContacts2IMAddress        Tag = 0x0C07
	TagContacts2IMAddress2       Tag = 0x0C08
	TagContacts2IMAddress3       Tag = 0x0C09
	TagContacts2ManagerName      Tag = 0x0C0A
	TagContacts2CompanyMainPhone Tag = 0x0C0B
	TagContacts2AccountName      Tag = 0x0C0C
	TagContacts2NickName         Tag = 0x0C0D
	TagContacts2MMS              Tag = 0x0C0E

	// Code page 13: Ping.
	TagPingPing              Tag = 0x0D05
	TagPingStatus            Tag = 0x0D07
	TagPingHeartbeatInterval Tag = 0x0D08
	TagPingFolders           Tag = 0x0D09
	TagPingFolder            Tag = 0x0D0A
	TagPingId                Tag = 0x0D0B
	TagPingClass             Tag = 0x0D0C
	TagPingMaxFolders        Tag = 0x0D0D

	// Code page 14: Provision.
	TagProvisionProvision                                Tag = 0x0E05
	TagProvisionPolicies                                 Tag = 0x0E06
	TagProvisionPolicy                                   Tag = 0x0E07
	TagProvisionPolicyType                               Tag = 0x0E08
	TagProvisionPolicyKey                                Tag = 0x0E09
	TagProvisionData                                     Tag = 0x0E0A
	TagProvisionStatus                                   Tag = 0x0E0B
	TagProvisionRemoteWipe                               Tag = 0x0E0C
	TagProvisionEASProvisionDoc                          Tag = 0x0E0D
	TagProvisionDevicePasswordEnabled                    Tag = 0x0E0E
	TagProvisionAlphanumericDevicePasswordRequired       Tag = 0x0E0F
	TagProvisionRequireStorageCardEncryption             Tag = 0x0E10
	TagProvisionPasswordRecoveryEnabled                  Tag = 0x0E11
	TagProvisionAttachmentsEnabled                       Tag = 0x0E13
	TagProvisionMinDevicePasswordLength                  Tag = 0x0E14
	TagProvisionMaxInactivityTimeDeviceLock              Tag = 0x0E15
	TagProvisionMaxDevicePasswordFailedAttempts          Tag = 0x0E16
	TagProvisionMaxAttachmentSize                        Tag = 0x0E17
	TagProvisionAllowSimpleDevicePassword                Tag = 0x0E18
	TagProvisionDevicePasswordExpiration                 Tag = 0x0E19
	TagProvisionDevicePasswordHistory                    Tag = 0x0E1A
	TagProvisionAllowStorageCard                         Tag = 0x0E1B
	TagProvisionAllowCamera                              Tag = 0x0E1C
	TagProvisionRequireDeviceEncryption                  Tag = 0x0E1D
	TagProvisionAllowUnsignedApplications                Tag = 0x0E1E
	TagProvisionAllowUnsignedInstallationPackages        Tag = 0x0E1F
	TagProvisionMinDevicePasswordComplexCharacters       Tag = 0x0E20
	TagProvisionAllowWiFi                                Tag = 0x0E21
	TagProvisionAllowTextMessaging                       Tag = 0x0E22
	TagProvisionAllowPOPIMAPEmail                        Tag = 0x0E23
	TagProvisionAllowBluetooth                           Tag = 0x0E24
	TagProvisionAllowIrDA                                Tag = 0x0E25
	TagProvisionRequireManualSyncWhenRoaming             Tag = 0x0E26
	TagProvisionAllowDesktopSync                         Tag = 0x0E27
	TagProvisionMaxCalendarAgeFilter                     Tag = 0x0E28
	TagProvisionAllowHTMLEmail                           Tag = 0x0E29
	TagProvisionMaxEmailAgeFilter                        Tag = 0x0E2A
	TagProvisionMaxEmailBodyTruncationSize               Tag = 0x0E2B
	TagProvisionMaxEmailHTMLBodyTruncationSize           Tag = 0x0E2C
	TagProvisionRequireSignedSMIMEMessages               Tag = 0x0E2D
	TagProvisionRequireEncryptedSMIMEMessages            Tag = 0x0E2E
	TagProvisionRequireSignedSMIMEAlgorithm              Tag = 0x0E2F
	TagProvisionRequireEncryptionSMIMEAlgorithm          Tag = 0x0E30
	TagProvisionAllowSMIMEEncryptionAlgorithmNegotiation Tag = 0x0E31
	TagProvisionAllowSMIMESoftCerts                      Tag = 0x0E32
	TagProvisionAllowBrowser                             Tag = 0x0E33
	TagProvisionAllowConsumerEmail                       Tag = 0x0E34
	TagProvisionAllowRemoteDesktop                       Tag = 0x0E35
	TagProvisionAllowInternetSharing                     Tag = 0x0E36
	TagProvisionUnapprovedInROMApplicationList           Tag = 0x0E37
	TagProvisionApplicationName                          Tag = 0x0E38
	TagProvisionApprovedApplicationList                  Tag = 0x0E39
	TagProvisionHash                                     Tag = 0x0E3A
	TagProvisionAccountOnlyRemoteWipe                    Tag = 0x0E3B

	// Code page 15: Search.
	TagSearchSearch         Tag = 0x0F05
	TagSearchStore          Tag = 0x0F07
	TagSearchName           Tag = 0x0F08
	TagSearchQuery          Tag = 0x0F09
	TagSearchOptions        Tag = 0x0F0A
	TagSearchRange          Tag = 0x0F0B
	TagSearchStatus         Tag = 0x0F0C
	TagSearchResponse       Tag = 0x0F0D
	TagSearchResult         Tag = 0x0F0E
	TagSearchProperties     Tag = 0x0F0F
	TagSearchTotal          Tag = 0x0F10
	TagSearchEqualTo        Tag = 0x0F11
	TagSearchValue          Tag = 0x0F12
	TagSearchAnd            Tag = 0x0F13
	TagSearchOr             Tag = 0x0F14
	TagSearchFreeText       Tag = 0x0F15
	TagSearchDeepTraversal  Tag = 0x0F17
	TagSearchLongId         Tag = 0x0F18
	TagSearchRebuildResults Tag = 0x0F19
	TagSearchLessThan       Tag = 0x0F1A
	TagSearchGreaterThan    Tag = 0x0F1B
	TagSearchUserName       Tag = 0x0F1E
	TagSearchPassword       Tag = 0x0F1F
	TagSearchConversationId Tag = 0x0F20
	TagSearchPicture        Tag = 0x0F21
	TagSearchMaxSize        Tag = 0x0F22
	TagSearchMaxPictures    Tag = 0x0F23

	// Code page 16: Gal.
	TagGalDisplayName  Tag = 0x1005
	TagGalPhone        Tag = 0x1006
	TagGalOffice       Tag = 0x1007
	TagGalTitle        Tag = 0x1008
	TagGalCompany      Tag = 0x1009
	TagGalAlias        Tag = 0x100A
	TagGalFirstName    Tag = 0x100B
	TagGalLastName     Tag = 0x100C
	TagGalHomePhone    Tag = 0x100D
	TagGalMobilePhone  Tag = 0x100E
	TagGalEmailAddress Tag = 0x100F
	TagGalPicture      Tag = 0x1010
	TagGalStatus       Tag = 0x1011
	TagGalData         Tag = 0x1012

	// Code page 17: AirSyncBase.
	TagAirSyncBaseBodyPreference     Tag = 0x1105
	TagAirSyncBaseType               Tag = 0x1106
	TagAirSyncBaseTruncationSize     Tag = 0x1107
	TagAirSyncBaseAllOrNone          Tag = 0x1108
	TagAirSyncBaseBody               Tag = 0x110A
	TagAirSyncBaseData               Tag = 0x110B
	TagAirSyncBaseEstimatedDataSize  Tag = 0x110C
	TagAirSyncBaseTruncated          Tag = 0x110D
	TagAirSyncBaseAttachments        Tag = 0x110E
	TagAirSyncBaseAttachment         Tag = 0x110F
	TagAirSyncBaseDisplayName        Tag = 0x1110
	TagAirSyncBaseFileReference      Tag = 0x1111
	TagAirSyncBaseMethod             Tag = 0x1112
	TagAirSyncBaseContentId          Tag = 0x1113
	TagAirSyncBaseContentLocation    Tag = 0x1114
	TagAirSyncBaseIsInline           Tag = 0x1115
	TagAirSyncBaseNativeBodyType     Tag = 0x1116
	TagAirSyncBaseContentType        Tag = 0x1117
	TagAirSyncBasePreview            Tag = 0x1118
	TagAirSyncBaseBodyPartPreference Tag = 0x1119
	TagAirSyncBaseBodyPart           Tag = 0x111A
	TagAirSyncBaseStatus             Tag = 0x111B
	TagAirSyncBaseAdd                Tag = 0x111C
	TagAirSyncBaseDelete             Tag = 0x111D
	TagAirSyncBaseClientId           Tag = 0x111E
	TagAirSyncBaseContent            Tag = 0x111F
	TagAirSyncBaseLocation           Tag = 0x1120
	TagAirSyncBaseAnnotation         Tag = 0x1121
	TagAirSyncBaseStreet             Tag = 0x1122
	TagAirSyncBaseCity               Tag = 0x1123
	TagAirSyncBaseState              Tag = 0x1124
	TagAirSyncBaseCountry            Tag = 0x1125
	TagAirSyncBasePostalCode         Tag = 0x1126
	TagAirSyncBaseLatitude           Tag = 0x1127
	TagAirSyncBaseLongitude          Tag = 0x1128
	TagAirSyncBaseAccuracy           Tag = 0x1129
	TagAirSyncBaseAltitude           Tag = 0x112A
	TagAirSyncBaseAltitudeAccuracy   Tag = 0x112B
	TagAirSyncBaseLocationUri        Tag = 0x112C
	TagAirSyncBaseInstanceId         Tag = 0x112D

	// Code page 18: Settings.
	TagSettingsSettings                    Tag = 0x1205
	TagSettingsStatus                      Tag = 0x1206
	TagSettingsGet                         Tag = 0x1207
	TagSettingsSet                         Tag = 0x1208
	TagSettingsOof                         Tag = 0x1209
	TagSettingsOofState                    Tag = 0x120A
	TagSettingsStartTime                   Tag = 0x120B
	TagSettingsEndTime                     Tag = 0x120C
	TagSettingsOofMessage                  Tag = 0x120D
	TagSettingsAppliesToInternal           Tag = 0x120E
	TagSettingsAppliesToExternalKnown      Tag = 0x120F
	TagSettingsAppliesToExternalUnknown    Tag = 0x1210
	TagSettingsEnabled                     Tag = 0x1211
	TagSettingsReplyMessage                Tag = 0x1212
	TagSettingsBodyType                    Tag = 0x1213
	TagSettingsDevicePassword              Tag = 0x1214
	TagSettingsPassword                    Tag = 0x1215
	TagSettingsDeviceInformation           Tag = 0x1216
	TagSettingsModel                       Tag = 0x1217
	TagSettingsIMEI                        Tag = 0x1218
	TagSettingsFriendlyName                Tag = 0x1219
	TagSettingsOS                          Tag = 0x121A
	TagSettingsOSLanguage                  Tag = 0x121B
	TagSettingsPhoneNumber                 Tag = 0x121C
	TagSettingsUserInformation             Tag = 0x121D
	TagSettingsEmailAddresses              Tag = 0x121E
	TagSettingsSMTPAddress                 Tag = 0x121F
	TagSettingsUserAgent                   Tag = 0x1220
	TagSettingsEnableOutboundSMS           Tag = 0x1221
	TagSettingsMobileOperator              Tag = 0x1222
	TagSettingsPrimarySmtpAddress          Tag = 0x1223
	TagSettingsAccounts                    Tag = 0x1224
	TagSettingsAccount                     Tag = 0x1225
	TagSettingsAccountId                   Tag = 0x1226
	TagSettingsAccountName                 Tag = 0x1227
	TagSettingsUserDisplayName             Tag = 0x1228
	TagSettingsSendDisabled                Tag = 0x1229
	TagSettingsRightsManagementInformation Tag = 0x122B

	// Code page 19: DocumentLibrary.
	TagDocumentLibraryLinkId           Tag = 0x1305
	TagDocumentLibraryDisplayName      Tag = 0x1306
	TagDocumentLibraryIsFolder         Tag = 0x1307
	TagDocumentLibraryCreationDate     Tag = 0x1308
	TagDocumentLibraryLastModifiedDate Tag = 0x1309
	TagDocumentLibraryIsHidden         Tag = 0x130A
	TagDocumentLibraryContentLength    Tag = 0x130B
	TagDocumentLibraryContentType      Tag = 0x130C

	// Code page 20: ItemOperations.
	TagItemOperationsItemOperations      Tag = 0x1405
	TagItemOperationsFetch               Tag = 0x1406
	TagItemOperationsStore               Tag = 0x1407
	TagItemOperationsOptions             Tag = 0x1408
	TagItemOperationsRange               Tag = 0x1409
	TagItemOperationsTotal               Tag = 0x140A
	TagItemOperationsProperties          Tag = 0x140B
	TagItemOperationsData                Tag = 0x140C
	TagItemOperationsStatus              Tag = 0x140D
	TagItemOperationsResponse            Tag = 0x140E
	TagItemOperationsVersion             Tag = 0x140F
	TagItemOperationsSchema              Tag = 0x1410
	TagItemOperationsPart                Tag = 0x1411
	TagItemOperationsEmptyFolderContents Tag = 0x1412
	TagItemOperationsDeleteSubFolders    Tag = 0x1413
	TagItemOperationsUserName            Tag = 0x1414
	TagItemOperationsPassword            Tag = 0x1415
	TagItemOperationsMove                Tag = 0x1416
	TagItemOperationsDstFldId            Tag = 0x1417
	TagItemOperationsConversationId      Tag = 0x1418
	TagItemOperationsMoveAlways          Tag = 0x1419

	// Code page 21: ComposeMail.
	TagComposeMailSendMail        Tag = 0x1505
	TagComposeMailSmartForward    Tag = 0x1506
	TagComposeMailSmartReply      Tag = 0x1507
	TagComposeMailSaveInSentItems Tag = 0x1508
	TagComposeMailReplaceMime     Tag = 0x1509
	TagComposeMailSource          Tag = 0x150B
	TagComposeMailFolderId        Tag = 0x150C
	TagComposeMailItemId          Tag = 0x150D
	TagComposeMailLongId          Tag = 0x150E
	TagComposeMailInstanceId      Tag = 0x150F
	TagComposeMailMime            Tag = 0x1510
	TagComposeMailClientId        Tag = 0x1511
	TagComposeMailStatus          Tag = 0x1512
	TagComposeMailAccountId       Tag = 0x1513
	TagComposeMailForwardees      Tag = 0x1515
	TagComposeMailForwardee       Tag = 0x1516
	TagComposeMailName            Tag = 0x1517
	TagComposeMailEmail           Tag = 0x1518

	// Code page 22: Email2.
	TagEmail2UmCallerID            Tag = 0x1605
	TagEmail2UmUserNotes           Tag = 0x1606
	TagEmail2UmAttDuration         Tag = 0x1607
	TagEmail2UmAttOrder            Tag = 0x1608
	TagEmail2ConversationId        Tag = 0x1609
	TagEmail2ConversationIndex     Tag = 0x160A
	TagEmail2LastVerbExecuted      Tag = 0x160B
	TagEmail2LastVerbExecutionTime Tag = 0x160C
	TagEmail2ReceivedAsBcc         Tag = 0x160D
	TagEmail2Sender                Tag = 0x160E
	TagEmail2CalendarType          Tag = 0x160F
	TagEmail2IsLeapMonth           Tag = 0x1610
	TagEmail2AccountId             Tag = 0x1611
	TagEmail2FirstDayOfWeek        Tag = 0x1612
	TagEmail2MeetingMessageType    Tag = 0x1613
	TagEmail2IsDraft               Tag = 0x1615
	TagEmail2Bcc                   Tag = 0x1616
	TagEmail2Send                  Tag = 0x1617

	// Code page 23: Notes.
	TagNotesSubject          Tag = 0x1705
	TagNotesMessageClass     Tag = 0x1706
	TagNotesLastModifiedDate Tag = 0x1707
	TagNotesCategories       Tag = 0x1708
	TagNotesCategory         Tag = 0x1709

	// Code page 24: RightsManagement.
	TagRightsManagementRightsManagementSupport          Tag = 0x1805
	TagRightsManagementRightsManagementTemplates        Tag = 0x1806
	TagRightsManagementRightsManagementTemplate         Tag = 0x1807
	TagRightsManagementRightsManagementLicense          Tag = 0x1808
	TagRightsManagementEditAllowed                      Tag = 0x1809
	TagRightsManagementReplyAllowed                     Tag = 0x180A
	TagRightsManagementReplyAllAllowed                  Tag = 0x180B
	TagRightsManagementForwardAllowed                   Tag = 0x180C
	TagRightsManagementModifyRecipientsAllowed          Tag = 0x180D
	TagRightsManagementExtractAllowed                   Tag = 0x180E
	TagRightsManagementPrintAllowed                     Tag = 0x180F
	TagRightsManagementExportAllowed                    Tag = 0x1810
	TagRightsManagementProgrammaticAccessAllowed        Tag = 0x1811
	TagRightsManagementOwner                            Tag = 0x1812
	TagRightsManagementContentExpiryDate                Tag = 0x1813
	TagRightsManagementTemplateID                       Tag = 0x1814
	TagRightsManagementTemplateName                     Tag = 0x1815
	TagRightsManagementTemplateDescription              Tag = 0x1816
	TagRightsManagementContentOwner                     Tag = 0x1817
	TagRightsManagementRemoveRightsManagementProtection Tag = 0x1818

	// Code page 25: Find.
	TagFindFind                   Tag = 0x1905
	TagFindSearchId               Tag = 0x1906
	TagFindExecuteSearch          Tag = 0x1907
	TagFindMailBoxSearchCriterion Tag = 0x1908
	TagFindQuery                  Tag = 0x1909
	TagFindStatus                 Tag = 0x190A
	TagFindFreeText               Tag = 0x190B
	TagFindOptions                Tag = 0x190C
	TagFindRange                  Tag = 0x190D
	TagFindDeepTraversal          Tag = 0x190E
	TagFindResponse               Tag = 0x1911
	TagFindResult                 Tag = 0x1912
	TagFindProperties             Tag = 0x1913
	TagFindPreview                Tag = 0x1914
	TagFindHasAttachments         Tag = 0x1915
	TagFindTotal                  Tag = 0x1916
	TagFindDisplayCc              Tag = 0x1917
	TagFindDisplayBcc             Tag = 0x1918
	TagFindGalSearchCriterion     Tag = 0x1919
	TagFindMaxPictures            Tag = 0x1920
	TagFindMaxSize                Tag = 0x1921
	TagFindPicture                Tag = 0x1922
)

// codePageName maps a code page number to its spec name (debug/trace).
var codePageName = map[byte]string{
	0:  "AirSync",
	1:  "Contacts",
	2:  "Email",
	3:  "AirNotify",
	4:  "Calendar",
	5:  "Move",
	6:  "GetItemEstimate",
	7:  "FolderHierarchy",
	8:  "MeetingResponse",
	9:  "Tasks",
	10: "ResolveRecipients",
	11: "ValidateCert",
	12: "Contacts2",
	13: "Ping",
	14: "Provision",
	15: "Search",
	16: "Gal",
	17: "AirSyncBase",
	18: "Settings",
	19: "DocumentLibrary",
	20: "ItemOperations",
	21: "ComposeMail",
	22: "Email2",
	23: "Notes",
	24: "RightsManagement",
	25: "Find",
}

// tagNames maps every known Tag to its spec tag name.
var tagNames = map[Tag]string{
	TagAirSyncSync:                                       "Sync",
	TagAirSyncResponses:                                  "Responses",
	TagAirSyncAdd:                                        "Add",
	TagAirSyncChange:                                     "Change",
	TagAirSyncDelete:                                     "Delete",
	TagAirSyncFetch:                                      "Fetch",
	TagAirSyncSyncKey:                                    "SyncKey",
	TagAirSyncClientId:                                   "ClientId",
	TagAirSyncServerId:                                   "ServerId",
	TagAirSyncStatus:                                     "Status",
	TagAirSyncCollection:                                 "Collection",
	TagAirSyncClass:                                      "Class",
	TagAirSyncCollectionId:                               "CollectionId",
	TagAirSyncGetChanges:                                 "GetChanges",
	TagAirSyncMoreAvailable:                              "MoreAvailable",
	TagAirSyncWindowSize:                                 "WindowSize",
	TagAirSyncCommands:                                   "Commands",
	TagAirSyncOptions:                                    "Options",
	TagAirSyncFilterType:                                 "FilterType",
	TagAirSyncTruncation:                                 "Truncation",
	TagAirSyncConflict:                                   "Conflict",
	TagAirSyncCollections:                                "Collections",
	TagAirSyncApplicationData:                            "ApplicationData",
	TagAirSyncDeletesAsMoves:                             "DeletesAsMoves",
	TagAirSyncSupported:                                  "Supported",
	TagAirSyncSoftDelete:                                 "SoftDelete",
	TagAirSyncMIMESupport:                                "MIMESupport",
	TagAirSyncMIMETruncation:                             "MIMETruncation",
	TagAirSyncWait:                                       "Wait",
	TagAirSyncLimit:                                      "Limit",
	TagAirSyncPartial:                                    "Partial",
	TagAirSyncConversationMode:                           "ConversationMode",
	TagAirSyncMaxItems:                                   "MaxItems",
	TagAirSyncHeartbeatInterval:                          "HeartbeatInterval",
	TagContactsAnniversary:                               "Anniversary",
	TagContactsAssistantName:                             "AssistantName",
	TagContactsAssistantPhoneNumber:                      "AssistantPhoneNumber",
	TagContactsBirthday:                                  "Birthday",
	TagContactsBody:                                      "Body",
	TagContactsBodySize:                                  "BodySize",
	TagContactsBodyTruncated:                             "BodyTruncated",
	TagContactsBusiness2PhoneNumber:                      "Business2PhoneNumber",
	TagContactsBusinessAddressCity:                       "BusinessAddressCity",
	TagContactsBusinessAddressCountry:                    "BusinessAddressCountry",
	TagContactsBusinessAddressPostalCode:                 "BusinessAddressPostalCode",
	TagContactsBusinessAddressState:                      "BusinessAddressState",
	TagContactsBusinessAddressStreet:                     "BusinessAddressStreet",
	TagContactsBusinessFaxNumber:                         "BusinessFaxNumber",
	TagContactsBusinessPhoneNumber:                       "BusinessPhoneNumber",
	TagContactsCarPhoneNumber:                            "CarPhoneNumber",
	TagContactsCategories:                                "Categories",
	TagContactsCategory:                                  "Category",
	TagContactsChildren:                                  "Children",
	TagContactsChild:                                     "Child",
	TagContactsCompanyName:                               "CompanyName",
	TagContactsDepartment:                                "Department",
	TagContactsEmail1Address:                             "Email1Address",
	TagContactsEmail2Address:                             "Email2Address",
	TagContactsEmail3Address:                             "Email3Address",
	TagContactsFileAs:                                    "FileAs",
	TagContactsFirstName:                                 "FirstName",
	TagContactsHome2PhoneNumber:                          "Home2PhoneNumber",
	TagContactsHomeAddressCity:                           "HomeAddressCity",
	TagContactsHomeAddressCountry:                        "HomeAddressCountry",
	TagContactsHomeAddressPostalCode:                     "HomeAddressPostalCode",
	TagContactsHomeAddressState:                          "HomeAddressState",
	TagContactsHomeAddressStreet:                         "HomeAddressStreet",
	TagContactsHomeFaxNumber:                             "HomeFaxNumber",
	TagContactsHomePhoneNumber:                           "HomePhoneNumber",
	TagContactsJobTitle:                                  "JobTitle",
	TagContactsLastName:                                  "LastName",
	TagContactsMiddleName:                                "MiddleName",
	TagContactsMobilePhoneNumber:                         "MobilePhoneNumber",
	TagContactsOfficeLocation:                            "OfficeLocation",
	TagContactsOtherAddressCity:                          "OtherAddressCity",
	TagContactsOtherAddressCountry:                       "OtherAddressCountry",
	TagContactsOtherAddressPostalCode:                    "OtherAddressPostalCode",
	TagContactsOtherAddressState:                         "OtherAddressState",
	TagContactsOtherAddressStreet:                        "OtherAddressStreet",
	TagContactsPagerNumber:                               "PagerNumber",
	TagContactsRadioPhoneNumber:                          "RadioPhoneNumber",
	TagContactsSpouse:                                    "Spouse",
	TagContactsSuffix:                                    "Suffix",
	TagContactsTitle:                                     "Title",
	TagContactsWebPage:                                   "WebPage",
	TagContactsYomiCompanyName:                           "YomiCompanyName",
	TagContactsYomiFirstName:                             "YomiFirstName",
	TagContactsYomiLastName:                              "YomiLastName",
	TagContactsPicture:                                   "Picture",
	TagContactsAlias:                                     "Alias",
	TagContactsWeightedRank:                              "WeightedRank",
	TagEmailAttachment:                                   "Attachment",
	TagEmailAttachments:                                  "Attachments",
	TagEmailAttName:                                      "AttName",
	TagEmailAttSize:                                      "AttSize",
	TagEmailAtt0id:                                       "Att0id",
	TagEmailAttMethod:                                    "AttMethod",
	TagEmailBody:                                         "Body",
	TagEmailBodySize:                                     "BodySize",
	TagEmailBodyTruncated:                                "BodyTruncated",
	TagEmailDateReceived:                                 "DateReceived",
	TagEmailDisplayName:                                  "DisplayName",
	TagEmailDisplayTo:                                    "DisplayTo",
	TagEmailImportance:                                   "Importance",
	TagEmailMessageClass:                                 "MessageClass",
	TagEmailSubject:                                      "Subject",
	TagEmailRead:                                         "Read",
	TagEmailTo:                                           "To",
	TagEmailCc:                                           "Cc",
	TagEmailFrom:                                         "From",
	TagEmailReplyTo:                                      "ReplyTo",
	TagEmailAllDayEvent:                                  "AllDayEvent",
	TagEmailCategories:                                   "Categories",
	TagEmailCategory:                                     "Category",
	TagEmailDtStamp:                                      "DtStamp",
	TagEmailEndTime:                                      "EndTime",
	TagEmailInstanceType:                                 "InstanceType",
	TagEmailBusyStatus:                                   "BusyStatus",
	TagEmailLocation:                                     "Location",
	TagEmailMeetingRequest:                               "MeetingRequest",
	TagEmailOrganizer:                                    "Organizer",
	TagEmailRecurrenceId:                                 "RecurrenceId",
	TagEmailReminder:                                     "Reminder",
	TagEmailResponseRequested:                            "ResponseRequested",
	TagEmailRecurrences:                                  "Recurrences",
	TagEmailRecurrence:                                   "Recurrence",
	TagEmailType:                                         "Type",
	TagEmailUntil:                                        "Until",
	TagEmailOccurrences:                                  "Occurrences",
	TagEmailInterval:                                     "Interval",
	TagEmailDayOfWeek:                                    "DayOfWeek",
	TagEmailDayOfMonth:                                   "DayOfMonth",
	TagEmailWeekOfMonth:                                  "WeekOfMonth",
	TagEmailMonthOfYear:                                  "MonthOfYear",
	TagEmailStartTime:                                    "StartTime",
	TagEmailSensitivity:                                  "Sensitivity",
	TagEmailTimeZone:                                     "TimeZone",
	TagEmailGlobalObjId:                                  "GlobalObjId",
	TagEmailThreadTopic:                                  "ThreadTopic",
	TagEmailMIMEData:                                     "MIMEData",
	TagEmailMIMETruncated:                                "MIMETruncated",
	TagEmailMIMESize:                                     "MIMESize",
	TagEmailInternetCPID:                                 "InternetCPID",
	TagEmailFlag:                                         "Flag",
	TagEmailStatus:                                       "Status",
	TagEmailContentClass:                                 "ContentClass",
	TagEmailFlagType:                                     "FlagType",
	TagEmailCompleteTime:                                 "CompleteTime",
	TagEmailDisallowNewTimeProposal:                      "DisallowNewTimeProposal",
	TagCalendarTimezone:                                  "Timezone",
	TagCalendarAllDayEvent:                               "AllDayEvent",
	TagCalendarAttendees:                                 "Attendees",
	TagCalendarAttendee:                                  "Attendee",
	TagCalendarEmail:                                     "Email",
	TagCalendarName:                                      "Name",
	TagCalendarBody:                                      "Body",
	TagCalendarBodyTruncated:                             "BodyTruncated",
	TagCalendarBusyStatus:                                "BusyStatus",
	TagCalendarCategories:                                "Categories",
	TagCalendarCategory:                                  "Category",
	TagCalendarDtStamp:                                   "DtStamp",
	TagCalendarEndTime:                                   "EndTime",
	TagCalendarException:                                 "Exception",
	TagCalendarExceptions:                                "Exceptions",
	TagCalendarDeleted:                                   "Deleted",
	TagCalendarExceptionStartTime:                        "ExceptionStartTime",
	TagCalendarLocation:                                  "Location",
	TagCalendarMeetingStatus:                             "MeetingStatus",
	TagCalendarOrganizerEmail:                            "OrganizerEmail",
	TagCalendarOrganizerName:                             "OrganizerName",
	TagCalendarRecurrence:                                "Recurrence",
	TagCalendarType:                                      "Type",
	TagCalendarUntil:                                     "Until",
	TagCalendarOccurrences:                               "Occurrences",
	TagCalendarInterval:                                  "Interval",
	TagCalendarDayOfWeek:                                 "DayOfWeek",
	TagCalendarDayOfMonth:                                "DayOfMonth",
	TagCalendarWeekOfMonth:                               "WeekOfMonth",
	TagCalendarMonthOfYear:                               "MonthOfYear",
	TagCalendarReminder:                                  "Reminder",
	TagCalendarSensitivity:                               "Sensitivity",
	TagCalendarSubject:                                   "Subject",
	TagCalendarStartTime:                                 "StartTime",
	TagCalendarUID:                                       "UID",
	TagCalendarAttendeeStatus:                            "AttendeeStatus",
	TagCalendarAttendeeType:                              "AttendeeType",
	TagCalendarDisallowNewTimeProposal:                   "DisallowNewTimeProposal",
	TagCalendarResponseRequested:                         "ResponseRequested",
	TagCalendarAppointmentReplyTime:                      "AppointmentReplyTime",
	TagCalendarResponseType:                              "ResponseType",
	TagCalendarCalendarType:                              "CalendarType",
	TagCalendarIsLeapMonth:                               "IsLeapMonth",
	TagCalendarFirstDayOfWeek:                            "FirstDayOfWeek",
	TagCalendarOnlineMeetingConfLink:                     "OnlineMeetingConfLink",
	TagCalendarOnlineMeetingExternalLink:                 "OnlineMeetingExternalLink",
	TagCalendarClientUid:                                 "ClientUid",
	TagMoveMoveItems:                                     "MoveItems",
	TagMoveMove:                                          "Move",
	TagMoveSrcMsgId:                                      "SrcMsgId",
	TagMoveSrcFldId:                                      "SrcFldId",
	TagMoveDstFldId:                                      "DstFldId",
	TagMoveResponse:                                      "Response",
	TagMoveStatus:                                        "Status",
	TagMoveDstMsgId:                                      "DstMsgId",
	TagGetItemEstimateGetItemEstimate:                    "GetItemEstimate",
	TagGetItemEstimateCollections:                        "Collections",
	TagGetItemEstimateCollection:                         "Collection",
	TagGetItemEstimateClass:                              "Class",
	TagGetItemEstimateCollectionId:                       "CollectionId",
	TagGetItemEstimateEstimate:                           "Estimate",
	TagGetItemEstimateResponse:                           "Response",
	TagGetItemEstimateStatus:                             "Status",
	TagFolderHierarchyFolders:                            "Folders",
	TagFolderHierarchyFolder:                             "Folder",
	TagFolderHierarchyDisplayName:                        "DisplayName",
	TagFolderHierarchyServerId:                           "ServerId",
	TagFolderHierarchyParentId:                           "ParentId",
	TagFolderHierarchyType:                               "Type",
	TagFolderHierarchyStatus:                             "Status",
	TagFolderHierarchyChanges:                            "Changes",
	TagFolderHierarchyAdd:                                "Add",
	TagFolderHierarchyDelete:                             "Delete",
	TagFolderHierarchyUpdate:                             "Update",
	TagFolderHierarchySyncKey:                            "SyncKey",
	TagFolderHierarchyFolderCreate:                       "FolderCreate",
	TagFolderHierarchyFolderDelete:                       "FolderDelete",
	TagFolderHierarchyFolderUpdate:                       "FolderUpdate",
	TagFolderHierarchyFolderSync:                         "FolderSync",
	TagFolderHierarchyCount:                              "Count",
	TagMeetingResponseCalendarId:                         "CalendarId",
	TagMeetingResponseCollectionId:                       "CollectionId",
	TagMeetingResponseMeetingResponse:                    "MeetingResponse",
	TagMeetingResponseRequestId:                          "RequestId",
	TagMeetingResponseRequest:                            "Request",
	TagMeetingResponseResult:                             "Result",
	TagMeetingResponseStatus:                             "Status",
	TagMeetingResponseUserResponse:                       "UserResponse",
	TagMeetingResponseInstanceId:                         "InstanceId",
	TagMeetingResponseProposedStartTime:                  "ProposedStartTime",
	TagMeetingResponseProposedEndTime:                    "ProposedEndTime",
	TagMeetingResponseSendResponse:                       "SendResponse",
	TagTasksBody:                                         "Body",
	TagTasksBodySize:                                     "BodySize",
	TagTasksBodyTruncated:                                "BodyTruncated",
	TagTasksCategories:                                   "Categories",
	TagTasksCategory:                                     "Category",
	TagTasksComplete:                                     "Complete",
	TagTasksDateCompleted:                                "DateCompleted",
	TagTasksDueDate:                                      "DueDate",
	TagTasksUtcDueDate:                                   "UtcDueDate",
	TagTasksImportance:                                   "Importance",
	TagTasksRecurrence:                                   "Recurrence",
	TagTasksType:                                         "Type",
	TagTasksStart:                                        "Start",
	TagTasksUntil:                                        "Until",
	TagTasksOccurrences:                                  "Occurrences",
	TagTasksInterval:                                     "Interval",
	TagTasksDayOfMonth:                                   "DayOfMonth",
	TagTasksDayOfWeek:                                    "DayOfWeek",
	TagTasksWeekOfMonth:                                  "WeekOfMonth",
	TagTasksMonthOfYear:                                  "MonthOfYear",
	TagTasksRegenerate:                                   "Regenerate",
	TagTasksDeadOccur:                                    "DeadOccur",
	TagTasksReminderSet:                                  "ReminderSet",
	TagTasksReminderTime:                                 "ReminderTime",
	TagTasksSensitivity:                                  "Sensitivity",
	TagTasksStartDate:                                    "StartDate",
	TagTasksUtcStartDate:                                 "UtcStartDate",
	TagTasksSubject:                                      "Subject",
	TagTasksOrdinalDate:                                  "OrdinalDate",
	TagTasksSubOrdinalDate:                               "SubOrdinalDate",
	TagTasksCalendarType:                                 "CalendarType",
	TagTasksIsLeapMonth:                                  "IsLeapMonth",
	TagTasksFirstDayOfWeek:                               "FirstDayOfWeek",
	TagResolveRecipientsResolveRecipients:                "ResolveRecipients",
	TagResolveRecipientsResponse:                         "Response",
	TagResolveRecipientsStatus:                           "Status",
	TagResolveRecipientsType:                             "Type",
	TagResolveRecipientsRecipient:                        "Recipient",
	TagResolveRecipientsDisplayName:                      "DisplayName",
	TagResolveRecipientsEmailAddress:                     "EmailAddress",
	TagResolveRecipientsCertificates:                     "Certificates",
	TagResolveRecipientsCertificate:                      "Certificate",
	TagResolveRecipientsMiniCertificate:                  "MiniCertificate",
	TagResolveRecipientsOptions:                          "Options",
	TagResolveRecipientsTo:                               "To",
	TagResolveRecipientsCertificateRetrieval:             "CertificateRetrieval",
	TagResolveRecipientsRecipientCount:                   "RecipientCount",
	TagResolveRecipientsMaxCertificates:                  "MaxCertificates",
	TagResolveRecipientsMaxAmbiguousRecipients:           "MaxAmbiguousRecipients",
	TagResolveRecipientsCertificateCount:                 "CertificateCount",
	TagResolveRecipientsAvailability:                     "Availability",
	TagResolveRecipientsStartTime:                        "StartTime",
	TagResolveRecipientsEndTime:                          "EndTime",
	TagResolveRecipientsMergedFreeBusy:                   "MergedFreeBusy",
	TagResolveRecipientsPicture:                          "Picture",
	TagResolveRecipientsMaxSize:                          "MaxSize",
	TagResolveRecipientsData:                             "Data",
	TagResolveRecipientsMaxPictures:                      "MaxPictures",
	TagValidateCertValidateCert:                          "ValidateCert",
	TagValidateCertCertificates:                          "Certificates",
	TagValidateCertCertificate:                           "Certificate",
	TagValidateCertCertificateChain:                      "CertificateChain",
	TagValidateCertCheckCRL:                              "CheckCRL",
	TagValidateCertStatus:                                "Status",
	TagContacts2CustomerId:                               "CustomerId",
	TagContacts2GovernmentId:                             "GovernmentId",
	TagContacts2IMAddress:                                "IMAddress",
	TagContacts2IMAddress2:                               "IMAddress2",
	TagContacts2IMAddress3:                               "IMAddress3",
	TagContacts2ManagerName:                              "ManagerName",
	TagContacts2CompanyMainPhone:                         "CompanyMainPhone",
	TagContacts2AccountName:                              "AccountName",
	TagContacts2NickName:                                 "NickName",
	TagContacts2MMS:                                      "MMS",
	TagPingPing:                                          "Ping",
	TagPingStatus:                                        "Status",
	TagPingHeartbeatInterval:                             "HeartbeatInterval",
	TagPingFolders:                                       "Folders",
	TagPingFolder:                                        "Folder",
	TagPingId:                                            "Id",
	TagPingClass:                                         "Class",
	TagPingMaxFolders:                                    "MaxFolders",
	TagProvisionProvision:                                "Provision",
	TagProvisionPolicies:                                 "Policies",
	TagProvisionPolicy:                                   "Policy",
	TagProvisionPolicyType:                               "PolicyType",
	TagProvisionPolicyKey:                                "PolicyKey",
	TagProvisionData:                                     "Data",
	TagProvisionStatus:                                   "Status",
	TagProvisionRemoteWipe:                               "RemoteWipe",
	TagProvisionEASProvisionDoc:                          "EASProvisionDoc",
	TagProvisionDevicePasswordEnabled:                    "DevicePasswordEnabled",
	TagProvisionAlphanumericDevicePasswordRequired:       "AlphanumericDevicePasswordRequired",
	TagProvisionRequireStorageCardEncryption:             "RequireStorageCardEncryption",
	TagProvisionPasswordRecoveryEnabled:                  "PasswordRecoveryEnabled",
	TagProvisionAttachmentsEnabled:                       "AttachmentsEnabled",
	TagProvisionMinDevicePasswordLength:                  "MinDevicePasswordLength",
	TagProvisionMaxInactivityTimeDeviceLock:              "MaxInactivityTimeDeviceLock",
	TagProvisionMaxDevicePasswordFailedAttempts:          "MaxDevicePasswordFailedAttempts",
	TagProvisionMaxAttachmentSize:                        "MaxAttachmentSize",
	TagProvisionAllowSimpleDevicePassword:                "AllowSimpleDevicePassword",
	TagProvisionDevicePasswordExpiration:                 "DevicePasswordExpiration",
	TagProvisionDevicePasswordHistory:                    "DevicePasswordHistory",
	TagProvisionAllowStorageCard:                         "AllowStorageCard",
	TagProvisionAllowCamera:                              "AllowCamera",
	TagProvisionRequireDeviceEncryption:                  "RequireDeviceEncryption",
	TagProvisionAllowUnsignedApplications:                "AllowUnsignedApplications",
	TagProvisionAllowUnsignedInstallationPackages:        "AllowUnsignedInstallationPackages",
	TagProvisionMinDevicePasswordComplexCharacters:       "MinDevicePasswordComplexCharacters",
	TagProvisionAllowWiFi:                                "AllowWiFi",
	TagProvisionAllowTextMessaging:                       "AllowTextMessaging",
	TagProvisionAllowPOPIMAPEmail:                        "AllowPOPIMAPEmail",
	TagProvisionAllowBluetooth:                           "AllowBluetooth",
	TagProvisionAllowIrDA:                                "AllowIrDA",
	TagProvisionRequireManualSyncWhenRoaming:             "RequireManualSyncWhenRoaming",
	TagProvisionAllowDesktopSync:                         "AllowDesktopSync",
	TagProvisionMaxCalendarAgeFilter:                     "MaxCalendarAgeFilter",
	TagProvisionAllowHTMLEmail:                           "AllowHTMLEmail",
	TagProvisionMaxEmailAgeFilter:                        "MaxEmailAgeFilter",
	TagProvisionMaxEmailBodyTruncationSize:               "MaxEmailBodyTruncationSize",
	TagProvisionMaxEmailHTMLBodyTruncationSize:           "MaxEmailHTMLBodyTruncationSize",
	TagProvisionRequireSignedSMIMEMessages:               "RequireSignedSMIMEMessages",
	TagProvisionRequireEncryptedSMIMEMessages:            "RequireEncryptedSMIMEMessages",
	TagProvisionRequireSignedSMIMEAlgorithm:              "RequireSignedSMIMEAlgorithm",
	TagProvisionRequireEncryptionSMIMEAlgorithm:          "RequireEncryptionSMIMEAlgorithm",
	TagProvisionAllowSMIMEEncryptionAlgorithmNegotiation: "AllowSMIMEEncryptionAlgorithmNegotiation",
	TagProvisionAllowSMIMESoftCerts:                      "AllowSMIMESoftCerts",
	TagProvisionAllowBrowser:                             "AllowBrowser",
	TagProvisionAllowConsumerEmail:                       "AllowConsumerEmail",
	TagProvisionAllowRemoteDesktop:                       "AllowRemoteDesktop",
	TagProvisionAllowInternetSharing:                     "AllowInternetSharing",
	TagProvisionUnapprovedInROMApplicationList:           "UnapprovedInROMApplicationList",
	TagProvisionApplicationName:                          "ApplicationName",
	TagProvisionApprovedApplicationList:                  "ApprovedApplicationList",
	TagProvisionHash:                                     "Hash",
	TagProvisionAccountOnlyRemoteWipe:                    "AccountOnlyRemoteWipe",
	TagSearchSearch:                                      "Search",
	TagSearchStore:                                       "Store",
	TagSearchName:                                        "Name",
	TagSearchQuery:                                       "Query",
	TagSearchOptions:                                     "Options",
	TagSearchRange:                                       "Range",
	TagSearchStatus:                                      "Status",
	TagSearchResponse:                                    "Response",
	TagSearchResult:                                      "Result",
	TagSearchProperties:                                  "Properties",
	TagSearchTotal:                                       "Total",
	TagSearchEqualTo:                                     "EqualTo",
	TagSearchValue:                                       "Value",
	TagSearchAnd:                                         "And",
	TagSearchOr:                                          "Or",
	TagSearchFreeText:                                    "FreeText",
	TagSearchDeepTraversal:                               "DeepTraversal",
	TagSearchLongId:                                      "LongId",
	TagSearchRebuildResults:                              "RebuildResults",
	TagSearchLessThan:                                    "LessThan",
	TagSearchGreaterThan:                                 "GreaterThan",
	TagSearchUserName:                                    "UserName",
	TagSearchPassword:                                    "Password",
	TagSearchConversationId:                              "ConversationId",
	TagSearchPicture:                                     "Picture",
	TagSearchMaxSize:                                     "MaxSize",
	TagSearchMaxPictures:                                 "MaxPictures",
	TagGalDisplayName:                                    "DisplayName",
	TagGalPhone:                                          "Phone",
	TagGalOffice:                                         "Office",
	TagGalTitle:                                          "Title",
	TagGalCompany:                                        "Company",
	TagGalAlias:                                          "Alias",
	TagGalFirstName:                                      "FirstName",
	TagGalLastName:                                       "LastName",
	TagGalHomePhone:                                      "HomePhone",
	TagGalMobilePhone:                                    "MobilePhone",
	TagGalEmailAddress:                                   "EmailAddress",
	TagGalPicture:                                        "Picture",
	TagGalStatus:                                         "Status",
	TagGalData:                                           "Data",
	TagAirSyncBaseBodyPreference:                         "BodyPreference",
	TagAirSyncBaseType:                                   "Type",
	TagAirSyncBaseTruncationSize:                         "TruncationSize",
	TagAirSyncBaseAllOrNone:                              "AllOrNone",
	TagAirSyncBaseBody:                                   "Body",
	TagAirSyncBaseData:                                   "Data",
	TagAirSyncBaseEstimatedDataSize:                      "EstimatedDataSize",
	TagAirSyncBaseTruncated:                              "Truncated",
	TagAirSyncBaseAttachments:                            "Attachments",
	TagAirSyncBaseAttachment:                             "Attachment",
	TagAirSyncBaseDisplayName:                            "DisplayName",
	TagAirSyncBaseFileReference:                          "FileReference",
	TagAirSyncBaseMethod:                                 "Method",
	TagAirSyncBaseContentId:                              "ContentId",
	TagAirSyncBaseContentLocation:                        "ContentLocation",
	TagAirSyncBaseIsInline:                               "IsInline",
	TagAirSyncBaseNativeBodyType:                         "NativeBodyType",
	TagAirSyncBaseContentType:                            "ContentType",
	TagAirSyncBasePreview:                                "Preview",
	TagAirSyncBaseBodyPartPreference:                     "BodyPartPreference",
	TagAirSyncBaseBodyPart:                               "BodyPart",
	TagAirSyncBaseStatus:                                 "Status",
	TagAirSyncBaseAdd:                                    "Add",
	TagAirSyncBaseDelete:                                 "Delete",
	TagAirSyncBaseClientId:                               "ClientId",
	TagAirSyncBaseContent:                                "Content",
	TagAirSyncBaseLocation:                               "Location",
	TagAirSyncBaseAnnotation:                             "Annotation",
	TagAirSyncBaseStreet:                                 "Street",
	TagAirSyncBaseCity:                                   "City",
	TagAirSyncBaseState:                                  "State",
	TagAirSyncBaseCountry:                                "Country",
	TagAirSyncBasePostalCode:                             "PostalCode",
	TagAirSyncBaseLatitude:                               "Latitude",
	TagAirSyncBaseLongitude:                              "Longitude",
	TagAirSyncBaseAccuracy:                               "Accuracy",
	TagAirSyncBaseAltitude:                               "Altitude",
	TagAirSyncBaseAltitudeAccuracy:                       "AltitudeAccuracy",
	TagAirSyncBaseLocationUri:                            "LocationUri",
	TagAirSyncBaseInstanceId:                             "InstanceId",
	TagSettingsSettings:                                  "Settings",
	TagSettingsStatus:                                    "Status",
	TagSettingsGet:                                       "Get",
	TagSettingsSet:                                       "Set",
	TagSettingsOof:                                       "Oof",
	TagSettingsOofState:                                  "OofState",
	TagSettingsStartTime:                                 "StartTime",
	TagSettingsEndTime:                                   "EndTime",
	TagSettingsOofMessage:                                "OofMessage",
	TagSettingsAppliesToInternal:                         "AppliesToInternal",
	TagSettingsAppliesToExternalKnown:                    "AppliesToExternalKnown",
	TagSettingsAppliesToExternalUnknown:                  "AppliesToExternalUnknown",
	TagSettingsEnabled:                                   "Enabled",
	TagSettingsReplyMessage:                              "ReplyMessage",
	TagSettingsBodyType:                                  "BodyType",
	TagSettingsDevicePassword:                            "DevicePassword",
	TagSettingsPassword:                                  "Password",
	TagSettingsDeviceInformation:                         "DeviceInformation",
	TagSettingsModel:                                     "Model",
	TagSettingsIMEI:                                      "IMEI",
	TagSettingsFriendlyName:                              "FriendlyName",
	TagSettingsOS:                                        "OS",
	TagSettingsOSLanguage:                                "OSLanguage",
	TagSettingsPhoneNumber:                               "PhoneNumber",
	TagSettingsUserInformation:                           "UserInformation",
	TagSettingsEmailAddresses:                            "EmailAddresses",
	TagSettingsSMTPAddress:                               "SMTPAddress",
	TagSettingsUserAgent:                                 "UserAgent",
	TagSettingsEnableOutboundSMS:                         "EnableOutboundSMS",
	TagSettingsMobileOperator:                            "MobileOperator",
	TagSettingsPrimarySmtpAddress:                        "PrimarySmtpAddress",
	TagSettingsAccounts:                                  "Accounts",
	TagSettingsAccount:                                   "Account",
	TagSettingsAccountId:                                 "AccountId",
	TagSettingsAccountName:                               "AccountName",
	TagSettingsUserDisplayName:                           "UserDisplayName",
	TagSettingsSendDisabled:                              "SendDisabled",
	TagSettingsRightsManagementInformation:               "RightsManagementInformation",
	TagDocumentLibraryLinkId:                             "LinkId",
	TagDocumentLibraryDisplayName:                        "DisplayName",
	TagDocumentLibraryIsFolder:                           "IsFolder",
	TagDocumentLibraryCreationDate:                       "CreationDate",
	TagDocumentLibraryLastModifiedDate:                   "LastModifiedDate",
	TagDocumentLibraryIsHidden:                           "IsHidden",
	TagDocumentLibraryContentLength:                      "ContentLength",
	TagDocumentLibraryContentType:                        "ContentType",
	TagItemOperationsItemOperations:                      "ItemOperations",
	TagItemOperationsFetch:                               "Fetch",
	TagItemOperationsStore:                               "Store",
	TagItemOperationsOptions:                             "Options",
	TagItemOperationsRange:                               "Range",
	TagItemOperationsTotal:                               "Total",
	TagItemOperationsProperties:                          "Properties",
	TagItemOperationsData:                                "Data",
	TagItemOperationsStatus:                              "Status",
	TagItemOperationsResponse:                            "Response",
	TagItemOperationsVersion:                             "Version",
	TagItemOperationsSchema:                              "Schema",
	TagItemOperationsPart:                                "Part",
	TagItemOperationsEmptyFolderContents:                 "EmptyFolderContents",
	TagItemOperationsDeleteSubFolders:                    "DeleteSubFolders",
	TagItemOperationsUserName:                            "UserName",
	TagItemOperationsPassword:                            "Password",
	TagItemOperationsMove:                                "Move",
	TagItemOperationsDstFldId:                            "DstFldId",
	TagItemOperationsConversationId:                      "ConversationId",
	TagItemOperationsMoveAlways:                          "MoveAlways",
	TagComposeMailSendMail:                               "SendMail",
	TagComposeMailSmartForward:                           "SmartForward",
	TagComposeMailSmartReply:                             "SmartReply",
	TagComposeMailSaveInSentItems:                        "SaveInSentItems",
	TagComposeMailReplaceMime:                            "ReplaceMime",
	TagComposeMailSource:                                 "Source",
	TagComposeMailFolderId:                               "FolderId",
	TagComposeMailItemId:                                 "ItemId",
	TagComposeMailLongId:                                 "LongId",
	TagComposeMailInstanceId:                             "InstanceId",
	TagComposeMailMime:                                   "Mime",
	TagComposeMailClientId:                               "ClientId",
	TagComposeMailStatus:                                 "Status",
	TagComposeMailAccountId:                              "AccountId",
	TagComposeMailForwardees:                             "Forwardees",
	TagComposeMailForwardee:                              "Forwardee",
	TagComposeMailName:                                   "Name",
	TagComposeMailEmail:                                  "Email",
	TagEmail2UmCallerID:                                  "UmCallerID",
	TagEmail2UmUserNotes:                                 "UmUserNotes",
	TagEmail2UmAttDuration:                               "UmAttDuration",
	TagEmail2UmAttOrder:                                  "UmAttOrder",
	TagEmail2ConversationId:                              "ConversationId",
	TagEmail2ConversationIndex:                           "ConversationIndex",
	TagEmail2LastVerbExecuted:                            "LastVerbExecuted",
	TagEmail2LastVerbExecutionTime:                       "LastVerbExecutionTime",
	TagEmail2ReceivedAsBcc:                               "ReceivedAsBcc",
	TagEmail2Sender:                                      "Sender",
	TagEmail2CalendarType:                                "CalendarType",
	TagEmail2IsLeapMonth:                                 "IsLeapMonth",
	TagEmail2AccountId:                                   "AccountId",
	TagEmail2FirstDayOfWeek:                              "FirstDayOfWeek",
	TagEmail2MeetingMessageType:                          "MeetingMessageType",
	TagEmail2IsDraft:                                     "IsDraft",
	TagEmail2Bcc:                                         "Bcc",
	TagEmail2Send:                                        "Send",
	TagNotesSubject:                                      "Subject",
	TagNotesMessageClass:                                 "MessageClass",
	TagNotesLastModifiedDate:                             "LastModifiedDate",
	TagNotesCategories:                                   "Categories",
	TagNotesCategory:                                     "Category",
	TagRightsManagementRightsManagementSupport:           "RightsManagementSupport",
	TagRightsManagementRightsManagementTemplates:         "RightsManagementTemplates",
	TagRightsManagementRightsManagementTemplate:          "RightsManagementTemplate",
	TagRightsManagementRightsManagementLicense:           "RightsManagementLicense",
	TagRightsManagementEditAllowed:                       "EditAllowed",
	TagRightsManagementReplyAllowed:                      "ReplyAllowed",
	TagRightsManagementReplyAllAllowed:                   "ReplyAllAllowed",
	TagRightsManagementForwardAllowed:                    "ForwardAllowed",
	TagRightsManagementModifyRecipientsAllowed:           "ModifyRecipientsAllowed",
	TagRightsManagementExtractAllowed:                    "ExtractAllowed",
	TagRightsManagementPrintAllowed:                      "PrintAllowed",
	TagRightsManagementExportAllowed:                     "ExportAllowed",
	TagRightsManagementProgrammaticAccessAllowed:         "ProgrammaticAccessAllowed",
	TagRightsManagementOwner:                             "Owner",
	TagRightsManagementContentExpiryDate:                 "ContentExpiryDate",
	TagRightsManagementTemplateID:                        "TemplateID",
	TagRightsManagementTemplateName:                      "TemplateName",
	TagRightsManagementTemplateDescription:               "TemplateDescription",
	TagRightsManagementContentOwner:                      "ContentOwner",
	TagRightsManagementRemoveRightsManagementProtection:  "RemoveRightsManagementProtection",
	TagFindFind:                                          "Find",
	TagFindSearchId:                                      "SearchId",
	TagFindExecuteSearch:                                 "ExecuteSearch",
	TagFindMailBoxSearchCriterion:                        "MailBoxSearchCriterion",
	TagFindQuery:                                         "Query",
	TagFindStatus:                                        "Status",
	TagFindFreeText:                                      "FreeText",
	TagFindOptions:                                       "Options",
	TagFindRange:                                         "Range",
	TagFindDeepTraversal:                                 "DeepTraversal",
	TagFindResponse:                                      "Response",
	TagFindResult:                                        "Result",
	TagFindProperties:                                    "Properties",
	TagFindPreview:                                       "Preview",
	TagFindHasAttachments:                                "HasAttachments",
	TagFindTotal:                                         "Total",
	TagFindDisplayCc:                                     "DisplayCc",
	TagFindDisplayBcc:                                    "DisplayBcc",
	TagFindGalSearchCriterion:                            "GalSearchCriterion",
	TagFindMaxPictures:                                   "MaxPictures",
	TagFindMaxSize:                                       "MaxSize",
	TagFindPicture:                                       "Picture",
}
