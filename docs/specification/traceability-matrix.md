# Traceability matrix

For every requirement of [requirements.md](requirements.md): the code that meets it, the tests that fail if it is violated, and its status.

Status values:

- **implemented**
- **deviation**: implemented differently from the specification on purpose; see [limitations](../limitations.md)
- **not applicable to a server library**: the requirement concerns data only the backend has, or a process; the row says which
- **optional, not implemented**: the specification allows it and the library does not do it
- **NOT COVERED**: no test pins the requirement; the row says what there is

Tests are named with their file. Three sources of evidence work across many rows: `TestGoldenResponses` compares replies byte for byte; `go run ./internal/schemacheck` validates the replies of the server tests against the schema of Appendix B (needs `xmllint`); `TestForeignClients_DriveEveryOperation` drives the server with pyopcxmlda, zeep and a Haskell client (needs rootless Docker). `backend/backendtest` is the conformance kit for backends; its tests show that it catches a backend that breaks a rule. The tests in `test/` are in modules of their own (`cd test/clientintegration && go test ./...`); the tests of `internal/schemacheck` that need `xmllint` have the build tag `gopcxmlda_capture`.

| Status | Rows |
|---|---|
| implemented | 147 |
| deviation | 18 |
| not applicable | 12 |
| optional, not implemented | 1 |
| NOT COVERED | 0 |
| total | 178 |

## Messages, namespaces, transport (§2.1, §2.2, §4)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-NS-001 | `internal/wire/dispatch.go`, `server/handler.go` | `server/wireformat_test.go`: `TestGoldenResponses`<br>`internal/wire/dispatch_test.go`: `TestIdentifyOperation_WrongNamespace`<br>`internal/schemacheck/selftest_test.go`: `TestSelfTestCorpus` | implemented | All replies of the server test suite are also validated against the schema of Appendix B by `internal/schemacheck`. |
| REQ-NS-002 | `internal/wire/namespace.go` | `internal/wire/dispatch_test.go`: `TestIdentifyOperation_AlternativePrefixesAndDefaultNamespace`<br>`internal/soap/envelope_test.go`: `TestEnvelope_AlternativePrefixesDoNotMatter`<br>`internal/wire/prefixscope_test.go`: `TestPrefixScope_AncestorDeclarations`<br>`internal/wire/namespace_test.go`: `TestResolveQNameIn_ElementLocalDeclarationWins` | implemented |  |
| REQ-TRANSPORT-001 | `internal/soap/envelope.go`, `server/handler.go` | `internal/soap/envelope_test.go`: `TestEnvelope_RejectsNonEnvelopeRoot`<br>`server/wireformat_test.go`: `TestGoldenResponses`<br>`server/soap12replies_test.go`: `TestSOAP12_RepliesAreTheSameInItsEnvelope`<br>`server/utf8_test.go`: `TestInvalidUTF8_IsRefused`<br>`server/encoding_test.go`: `TestInvalidEncoding_IsRefused`, `TestInvalidEncoding_OtherEncodings`<br>`server/encodingrule_test.go`: `TestEncodingRule`, `TestEncodingRule_Bounds`, `TestContentType_HeaderLines`, `TestEncodingRefusals_SOAPVersion`<br>`server/contenttype_test.go`: `TestContentType_UnreadableIsRefused`, `TestContentType_Statuses`<br>`server/declaration_test.go`: `TestXMLDeclaration_TheDeclaredEncodingIsApplied`, `TestXMLDeclaration_Malformed` | implemented | A request whose [encoding](../limitations.md#the-encoding-of-a-request) is in doubt is refused. The server also understands SOAP 1.2 and answers in it. The foreign-client checks (`test/dockerintegration/clients/`, run by `TestForeignClients_DriveEveryOperation`) drive all operations over SOAP. |
| REQ-TRANSPORT-002 | `server/handler.go`, `server/server.go` | `server/server_test.go`: `TestServer_ListensAndShutsDown`<br>`server/dispatch_test.go`: `TestServeHTTP_MethodNotAllowed`<br>`test/dockerintegration/foreignclients_test.go`: `TestForeignClients_DriveEveryOperation` | implemented |  |
| REQ-TRANSPORT-003 | `server/handler.go`, `internal/wire/dispatch.go` | `server/httpmethod_test.go`: `TestSOAPAction`<br>`server/dispatch_test.go`: `TestCheckSOAPAction`<br>`internal/wire/dispatch_test.go`: `TestIdentifyOperation_AllEightOperations` | implemented | A missing or different `SOAPAction` is accepted as well. |
| REQ-TRANSPORT-004 | `internal/wire/namespace.go` | `server/doctype_test.go`: `TestDocumentTypeDeclaration_IsRefused`, `TestMarkupDeclaration_IsRefused`, `TestMarkupDeclaration_LookalikesPass`<br>`server/writtenvalue_test.go`: `TestWrite_ADeclarationInAValueRefusesTheRequest` | implemented | Processing instructions, which SOAP does not allow either, are accepted ([limitations](../limitations.md#requests)). |
| REQ-TRANSPORT-005 | `server/handler.go`, `server/errors.go` | `server/envelopens_test.go`: `TestEnvelopeNamespace` | deviation: The form of the fault is chosen by `Content-Type`, and it has no `Upgrade` header block. ([limitations](../limitations.md#the-form-of-a-versionmismatch-fault)) | An Envelope without a namespace is read as SOAP 1.1. |
| REQ-TRANSPORT-006 | `server/handler.go`, `internal/soap/envelope.go` | `server/envelopens_test.go`: `TestEnvelopeChildren` | implemented | The order of `Header` and `Body` is not checked. |

## Localization (§2.4)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-TIME-003 | `server/opcontext.go` | `server/faulttext_test.go`: `TestRevisedLocaleID_IsTheNegotiatedLocale`<br>`server/getstatus_test.go`: `TestHandleGetStatus_LocaleRequested_RefetchesWithRevisedLocale` | implemented | The attribute is filled in with every reply that has a `ReplyBase`, not only when it differs. |
| REQ-LOCALE-001 | `server/opcontext.go` | `server/opcontext_test.go`: `TestReviseLocale`<br>`server/faulttext_test.go`: `TestRevisedLocaleID_IsTheNegotiatedLocale` | implemented | The default is the first entry of `SupportedLocaleIDs`. |
| REQ-LOCALE-002 | `server/opcontext.go`, `internal/wire/requestoptions.go` | `server/locale_test.go`: `TestHandleGetStatus_InvariantLocale`<br>`server/faulttext_test.go`: `TestRevisedLocaleID_InvariantIsNamed`<br>`internal/wire/blankattr_test.go`: `TestRequestedLocaleID` | implemented |  |
| REQ-LOCALE-003 | `server/opcontext.go` | `server/opcontext_test.go`: `TestReviseLocale`<br>`server/auditfix_test.go`: `TestReviseLocale_LanguageFallback` | deviation: A request for `de-AT` can be answered with `de-DE`: another country of the same language is preferred over the default locale. ([limitations](../limitations.md#locale-fallback-within-a-language)) |  |
| REQ-LOCALE-004 | `server/opcontext.go`, `backend/backend.go` | `server/locale_test.go`: `TestLocale_ReachesTheBackend`, `TestLocale_RequestedReachesTheBackend`<br>`server/errors_test.go`: `TestErrorText_HookIsUsed` | implemented | The backend reads the locale from the context; localized content is the backend's. |

## Data management (§2.5): long poll, sampling rate, deadband, buffering, timestamps

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-SUBSCRIPTION-004 | `internal/subscription/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_MultipleHandlesInOneCall`, `TestPolledRefresh_CancelOneOfSeveral` | implemented |  |
| REQ-SUBSCRIPTION-005 | `internal/subscription/refresh.go`, `server/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_HoldTime_NoChanges_WaitsFullDuration`, `TestPolledRefresh_EarlyReturnOnChangeDuringWait`, `TestPolledRefresh_ChangeDuringHold_ReturnsFastAfterHoldElapses` | implemented | Page 14 also allows an early return to report an error; the server does not use that. |
| REQ-SUBSCRIPTION-016 | `internal/subscription/refresh.go` (`PolledRefreshFunc`) | `server/waittime_test.go`: `TestPolledRefresh_WaitTimeWithoutHoldTime`<br>`internal/subscription/waittime_test.go`: `TestPolledRefresh_WaitTimeWithoutHoldTime_IsIgnored` | implemented |  |
| REQ-SUBSCRIPTION-017 | `server/refresh.go` | `server/subscribe_test.go`: `TestHandlePolledRefresh_PastHoldTimeIsReached` | implemented |  |
| REQ-SUBSCRIPTION-018 | `server/refresh.go` (`resolveHoldTime`) | `server/subscribe_test.go`: `TestHandlePolledRefresh_HoldTimeBeyondMaxWait_ClampsByDefault`, `TestHandlePolledRefresh_HoldTimeBeyondMaxWait_StrictRejects` | deviation: By default the server shortens the `HoldTime` to `MaxPolledRefreshWait`; with `StrictHoldTime` it refuses it. ([limitations](../limitations.md#a-far-holdtime-is-shortened)) |  |
| REQ-SAMPLING-001 | `server/subscribe.go`, `internal/subscription/create.go` | `server/samplingrate_test.go`: `TestHandleSubscribe_SamplingRateZeroIsTheFastest`<br>`internal/wire/itemparams_test.go`: `TestMergeItemParams_Precedence` | implemented |  |
| REQ-SAMPLING-002 | `server/subscribe.go`, `internal/subscription/create.go` | `server/samplingrate_test.go`: `TestHandleSubscribe_SamplingRateZeroIsTheFastest` | implemented | The fastest rate is `MinSamplingRate` (100 ms by default), or what `backend.SamplingRateReviser` returns. |
| REQ-SAMPLING-003 | `internal/subscription/create.go` | `server/samplingrate_test.go`: `TestHandleSubscribe_RevisedRateIsTheRealOne`<br>`internal/subscription/create_test.go`: `TestCreate_BackendRevisesSamplingRate`<br>`server/lossmark_test.go`: `TestSubscribe_RevisedRateIsToldWhateverTheCode` | deviation: The rate is as good as the answer of `backend.SamplingRateReviser`; without it the server promises what was asked for within its limits. ([limitations](../limitations.md#subscriptions)) |  |
| REQ-SAMPLING-004 | `server/subscribe.go` | `server/samplingrate_test.go`: `TestHandleSubscribe_ListSamplingRate` | implemented |  |
| REQ-SUBSCRIPTION-019 | `internal/subscription/poll.go` | `internal/subscription/poll_test.go`: `TestPollOnce_HonorsPerItemSamplingRate`<br>`internal/subscription/samplingrate_test.go`: `TestPoll_EveryItemKeepsItsOwnRate`, `TestPoll_RealClock_SamplesEveryPeriod` | implemented |  |
| REQ-DEADBAND-001 | `internal/subscription/create.go`, `internal/subscription/poll.go` | `internal/subscription/deadband_test.go`: `TestDeadband_IsMeasuredAgainstTheRange`<br>`server/deadband_test.go`: `TestHandleSubscribe_DeadbandOfTheRange` | deviation: For an item without both `highEU` and `lowEU` from the backend every change is reported. ([limitations](../limitations.md#subscriptions)) |  |
| REQ-DEADBAND-002 | `server/subscribe.go` | `server/auditfix_test.go`: `TestHandleSubscribe_DeadbandOutOfRangeIsRejected`<br>`internal/subscription/deadband_test.go`: `TestDeadband_IsMeasuredAgainstTheRange` | implemented | A value outside the range is `E_RANGE` for that item. |
| REQ-DEADBAND-003 | `internal/subscription/poll.go` | `internal/subscription/deadband_test.go`: `TestDeadband_IsMeasuredAgainstTheRange` | implemented |  |
| REQ-DEADBAND-004 | `internal/subscription/poll.go` | `internal/subscription/poll_test.go`: `TestSampleChanged_DeadbandAppliesToArrays`<br>`internal/subscription/deadband_test.go`: `TestDeadband_IsMeasuredAgainstTheRange` | implemented |  |
| REQ-SUBSCRIPTION-003 | `internal/wire/itemparams.go`, `server/subscribe.go` | `internal/wire/itemparams_test.go`: `TestMergeItemParams_Precedence`<br>`server/deadband_test.go`: `TestHandleSubscribe_DeadbandOfTheRange`<br>`server/samplingrate_test.go`: `TestHandleSubscribe_SamplingRateZeroIsTheFastest`<br>`server/subscribe_test.go`: `TestHandleSubscribe_HonorsReqType`<br>`server/hierarchy_test.go`: `TestSubscribe_ItemEnableBufferingOverridesTheList`, `TestSubscribe_ItemReqTypeOverridesTheList` | implemented | A blank `ReqType` on an item asks for the item's own type, and so overrides the list's too. |
| REQ-BUFFER-001 | `internal/subscription/poll.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_NoBuffering_KeepsOnlyLatest` | implemented |  |
| REQ-BUFFER-002 | `internal/subscription/poll.go`, `internal/subscription/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_Buffering_CapturesMultipleChanges`<br>`internal/subscription/order_test.go`: `TestPush_LaggingEventsStayInOrder` | implemented |  |
| REQ-BUFFER-003 | `internal/subscription/poll.go` | `internal/subscription/poll_test.go`: `TestApplyUpdate_NoDeadbandUnchanged`<br>`internal/subscription/refresh_test.go`: `TestPolledRefresh_NoHoldTime_ReturnsImmediately` | implemented |  |
| REQ-SUBSCRIPTION-007 | `internal/subscription/poll.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_BufferOverflow_SetsDataBufferOverflow`<br>`internal/subscription/manager_test.go`: `TestSampleBudget_ExhaustionDegradesToLatestValue`<br>`server/subscription_wire_test.go`: `TestHandlePolledRefresh_OverflowMarksTheAffectedItem` | implemented |  |
| REQ-BUFFER-004 | `internal/subscription/refresh.go`, `server/refresh.go` | `server/subscription_wire_test.go`: `TestHandlePolledRefresh_OverflowMarksTheAffectedItem`<br>`server/lossmark_test.go`: `TestPolledRefresh_LossIsMarkedWhateverTheCode` | implemented | The code replaces a success code of the backend on the marked entry. |
| REQ-TIMESTAMP-001 | `backend.ItemSample`, `internal/wire/itemvalue.go` | `internal/wire/itemvalue_test.go`: `TestItemValue_RoundTrip`<br>`server/arraytimestamp_test.go`: `TestArrayValue_HasOneTimestamp` | implemented |  |
| REQ-SUBSCRIPTION-012 | `internal/subscription/refresh.go`, `internal/subscription/push.go` | `internal/subscription/timestamps_test.go`: `TestPolledRefresh_SpecTimestampTable`, `TestPolledRefresh_ReturnAllItemsIsCurrent` | implemented | The timestamps of sampled values are the backend's own. |

## Faults and result codes (§2.6, §3.1.9)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-ERROR-001 | `server/errors.go`, `internal/soap/fault.go` | `server/errors_test.go`: `TestBackendErrorFault_ADR005Mapping`<br>`server/fault12_test.go`: `TestFault12_OnTheWire`<br>`server/wireformat_test.go`: `TestGoldenResponses` | deviation: A request the server cannot read is a `Client` / `Sender` fault without an OPC code. |  |
| REQ-ERROR-006 | `server/handler.go`, `server/errors.go` | `server/dispatch_test.go`: `TestServeHTTP_MalformedXML`, `TestServeHTTP_RecognizedOperationBadFieldDecode_ClientFault`<br>`server/requestfaults_test.go`: `TestRequestFaults` | implemented | Faults for unreadable requests carry the SOAP code `Client` / `Sender`, not an OPC code. |
| REQ-ERROR-007 | `internal/wire` (request decoders) | `internal/wire/blankattr_test.go`: `TestBlankAttributes_CountAsMissing`<br>`server/tolerated_test.go`: `TestWrite_WithoutReturnValuesOnReply`, `TestSubscribe_WithoutReturnValuesOnReply` | deviation: A `Write` or `Subscribe` without `ReturnValuesOnReply` is not refused; it counts as `false`. ([limitations](../limitations.md#a-missing-returnvaluesonreply-is-accepted)) |  |
| REQ-ERROR-008 | `server/texts.go` | `server/faulttext_test.go`: `TestFaultText_IsLocalized` | implemented | Texts other than English come from `Config.ErrorText`. |
| REQ-ERROR-009 | `server/errors.go`, `backend/backend.go` | `backend/errormapping_test.go`: `TestErrorCodeFor`<br>`server/dispatch_test.go`: `TestServeHTTP_BackendPanic_RecoveredAsFault`<br>`server/errors_test.go`: `TestBackendErrorFault_NeverLeaksInternalErrorText` | implemented |  |
| REQ-ERROR-002 | `server/itemvalue.go`, `server/write.go`, `server/subscribe.go` | `server/read_test.go`: `TestHandleRead_PartialSuccess`, `TestHandleRead_MalformedItemIsPerItemCondition` | implemented |  |
| REQ-ERROR-010 | `server/itemvalue.go` | `server/read_test.go`: `TestHandleRead_FailedItemReportsBadQuality`, `TestHandleRead_SuccessCodeKeepsValue` | implemented |  |
| REQ-ERROR-003 | `internal/wire/opcerrors.go`, `server/itemvalue.go` | `internal/wire/opcerrors_test.go`: `TestDedupeErrors`<br>`server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry`<br>`server/results_test.go`: `TestHandleGetProperties_PropertyConditionsAppearInErrors` | implemented |  |
| REQ-ERROR-011 | `server/texts.go` | `server/faulttext_test.go`: `TestVendorCode_AlwaysHasAText`<br>`server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry` | implemented |  |
| REQ-ERROR-015 | `server/texts.go` | `server/errors_test.go`: `TestErrorText_HookIsUsed` | implemented | Texts other than English come from `Config.ErrorText`. |
| REQ-ERROR-004 | `server/itemvalue.go` | `server/options_test.go`: `TestHandleRead_ReturnErrorTextGating`<br>`internal/wire/requestoptions_test.go`: `TestRequestOptions_DefaultsWhenUnset` | implemented |  |
| REQ-ERROR-012 | `internal/wire/browse.go`, `internal/wire/getproperties.go` | `server/wireformat_test.go`: `TestGoldenResponses`<br>`server/getproperties_test.go`: `TestHandleGetProperties_ReturnErrorText_DefaultsFalse` | implemented | For `Browse` the golden reply `testdata/golden/browse.response.xml` is what fails. |
| REQ-ERROR-005 | `xmlda/errors.go` | `xmlda/errors_test.go`: `TestStandardCodes_AllInOPCNamespace`, `TestErrorCode_IsErrorIsSuccess`<br>`backend/backendtest/backendtest_test.go`: `TestSuite_ChecksTheFormOfResultCodes` | implemented | The form of a vendor code is the backend's; the conformance kit `backend/backendtest` checks it. |
| REQ-ERROR-014 | `backend.Error`, `backend.Result` | none | not applicable to a server library | A rule for the backend's codes: the server cannot tell which condition a vendor code stands for. The conditions the server finds itself have standard codes. |

## Data types (§2.7, Appendix B)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-TYPE-001 | `xmlda/value.go`, `internal/wire/valuecodec.go` | `internal/wire/valuecodec_test.go`: `TestValue_ScalarRoundTrip`, `TestValue_DecimalRoundTrip`, `TestValue_QNameRoundTrip`, `TestValue_DurationRoundTrip`<br>`test/clientintegration/types_test.go`: `TestRealClient_ValueTypesRoundTrip` | implemented | See [type mapping](type-mapping.md). |
| REQ-TYPE-009 | `internal/wire/literals.go`, `internal/lexical` | `internal/wire/lexical_test.go`: `TestLiteralsOfUnderstoodTypes`, `TestToleratedLiterals`<br>`server/literals_test.go`: `TestImpossibleLiterals`<br>`internal/schemacheck/literals_test.go`: `TestLiterals_LibraryAgreesWithXmllint` | deviation: `True`, `nan`, `inf` and `infinity` in any letter case are accepted. ([limitations](../limitations.md#some-literals-that-xml-schema-does-not-have-are-accepted)) |  |
| REQ-TYPE-002 | `internal/wire/itemvalue.go` | `internal/wire/qualifier_test.go`: `TestItemValue_TransmitsWithQualifier`, `TestValueTypeQualifier_BothFormsAreEqual`<br>`server/qualifier_test.go`: `TestQualifiedTypes` | implemented |  |
| REQ-TYPE-010 | `internal/wire/itemvalue.go` | `internal/wire/qualifier_test.go`: `TestValueTypeQualifier_IgnoredForOtherTypes` | implemented |  |
| REQ-TYPE-007 | `internal/wire/rawvalue.go` | `internal/wire/valuecodec_test.go`: `TestValue_UnknownTypePassthrough`<br>`internal/wire/auditfix_test.go`: `TestUnknownType_RoundTripPreservesNamespaces`<br>`internal/wire/rawvalue_test.go`: `TestRawValue_UnrepresentableContentIsBadType` | deviation: Vendor types are passed through; a backend cannot construct one with content. ([limitations](../limitations.md#values-and-types)) | A value of an unknown type does not fail the request. |
| REQ-TYPE-005 | `xmlda/property.go`, `backend.Property` | `xmlda/property_test.go`: `TestStandardPropertyName`<br>`internal/wire/valuecodec_test.go`: `TestNewArrayValue_RoundTrip` | not applicable to a server library | Which items are enumerated and their texts are the backend's data. The library has the property IDs and the value types for them. |
| REQ-TYPE-011 | none | none | optional, not implemented | An enumeration value may be returned as string or as integer; the server does not map between the two by the requested type ([limitations](../limitations.md#values-and-types)). It converts values with `Value.ConvertTo`, and `ReqType` is not passed to the backend. |
| REQ-TYPE-003 | `internal/wire/valuecodec.go`, `xmlda/value.go` | `internal/wire/valuecodec_test.go`: `TestValue_ArrayRoundTrip_AllTypes`, `TestStringArray_NullElements`<br>`test/clientintegration/client_test.go`: `TestRealClient_WriteArray_DecodesCorrectly` | implemented |  |
| REQ-TYPE-004 | `internal/wire/valuecodec.go` | `internal/wire/valuecodec_test.go`: `TestValue_ArrayOfAnyType_NestedAndHeterogeneous`<br>`internal/wire/auditfix_test.go`: `TestDecodeArray_NilledElementWithoutType` | implemented | Arrays of `anyType` nest as deep as a request may nest elements: `Config.MaxElementDepth` (default 64) counts every level of the document, the envelope included. In a `Write`, `Value` is the sixth level, so 58 levels of `anyType` inside it fit, and one more makes the whole request a fault. |
| REQ-TYPE-012 | `xmlda/value.go` | `server/reqtype_limits_test.go`: `TestUndefinedTypeOfTheProtocol`<br>`internal/wire/valuecodec_test.go`: `TestValue_ScalarRoundTrip` | implemented | An undefined type name of the OPC namespace is `E_BADTYPE` on writing. |
| REQ-TYPE-014 | `xmlda/value.go` (`Decimal`) | `xmlda/convert_test.go`: `TestConvertTo_RoundTrip`<br>`internal/wire/valuecodec_test.go`: `TestValue_DecimalRoundTrip` | implemented | A `Decimal` keeps the literal, with any number of digits. |
| REQ-TYPE-015 | `internal/wire/valuecodec.go`, `xmlda/value.go` | `internal/wire/valuecodec_test.go`: `TestValue_AcceptedMeansEncodable`<br>`server/writtenvalue_test.go`: `TestQNameValue_NamespaceIsAURI` | implemented |  |
| REQ-TYPE-008 | `xmlda/value.go`, `server/itemvalue.go` | `internal/wire/nil_test.go`: `TestNewNil_OnTheWire`<br>`server/nilvalue_test.go`: `TestNilValue_IsLeftOut`<br>`server/write_test.go`: `TestHandleWrite_WhatAnItemSupplies` | deviation: The server leaves `Value` out; `xsi:nil` is accepted from a client. ([limitations](../limitations.md#a-nil-value-is-sent-by-leaving-out-value)) |  |

## Security (§2.8) and compliance (§2.9)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-SECURITY-001 | `server/server.go`, `server/handler.go` | `server/serverapi_test.go`: `TestServer_TLS`, `TestServer_Middleware` | deviation: The library has no authentication of its own. ([limitations](../limitations.md#transport-and-operation)) | Authentication is added in front of the handler. |
| REQ-SECURITY-002 | `server/write.go` (`Config.ReadOnly`) | `server/write_test.go`: `TestHandleWrite_ReadOnlyConfig_AccessDenied`, `TestHandleWrite_NilWriter_AccessDenied` | implemented | Each item is `E_ACCESS_DENIED`. |
| REQ-SECURITY-003 | `server/handler.go`, `internal/subscription/create.go` | `internal/subscription/create_test.go`: `TestCreate_SubscriptionCarriesRequestContextValues`<br>`server/serverapi_test.go`: `TestSubscriptionPolls_KeepTheSubscribersContext`, `TestServer_Middleware` | implemented | The backend gets the context of the request, also in the polls of a subscription; the decision is the backend's. |
| REQ-COMPLIANCE-001 | none | none | not applicable to a server library | A process requirement, not a behaviour of the library. No such suite has been run. |

## Common request and reply parts (§3, §3.1)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-SERVER-001 | `server/handler.go` | `internal/wire/dispatch_test.go`: `TestIdentifyOperation_AllEightOperations`<br>`test/dockerintegration/foreignclients_test.go`: `TestForeignClients_DriveEveryOperation`<br>`examples/basic-server/e2e_test.go`: `TestBasicServerEndToEnd` | deviation: `Browse` and `GetProperties` need an optional backend interface and are `E_NOTSUPPORTED` without it; without a `Writer` every write is `E_ACCESS_DENIED`. ([limitations](../limitations.md#transport-and-operation)) |  |
| REQ-HIER-001 | `internal/wire/itemparams.go` | `internal/wire/itemparams_test.go`: `TestMergeItemParams_Precedence`, `TestMergeItemParams_InheritanceWhenNotOverridden`<br>`server/read_test.go`: `TestHandleRead_RequestReachesTheBackend` | implemented |  |
| REQ-NULL-001 | `internal/wire/itemparams.go` | `internal/wire/itemparams_test.go`: `TestMergeItemParams_EmptyStringItemPathIsMeaningful`<br>`server/read_test.go`: `TestHandleRead_RequestReachesTheBackend`<br>`server/addressspace_test.go`: `TestHandleBrowse_MoreElementsAndContinuationPoint` | implemented |  |
| REQ-NULL-002 | `internal/wire` | `internal/wire/blankattr_test.go`: `TestBlankAttributes_CountAsMissing`<br>`server/blankattr_test.go`: `TestBlankAttributes_KeepTheDefaults` | implemented |  |
| REQ-TYPE-006 | `server/coerce.go`, `xmlda/convert.go` | `server/read_test.go`: `TestHandleRead_ReturnsTheRequestedType`<br>`server/reqtype_test.go`: `TestReqType_Converts`, `TestReqType_OutOfRange`<br>`server/subscribe_test.go`: `TestHandleSubscribe_HonorsReqType`<br>`xmlda/convert_test.go`: `TestConvertTo_Matrix` | deviation: Arrays, qualities, binary data and vendor types are not converted. ([limitations](../limitations.md#values-and-types)) |  |
| REQ-TYPE-013 | `server/coerce.go` | `server/reqtype_test.go`: `TestReqType_BlankMeansCanonical` | implemented |  |
| REQ-ITEM-001 | `internal/wire/itemparams.go` | `internal/wire/blankattr_test.go`: `TestBlankAttributes_CountAsMissing`<br>`server/tolerated_test.go`: `TestItemWithoutItemName_ReachesTheBackend` | deviation: An item without `ItemName` is not refused; the backend gets an empty name. ([limitations](../limitations.md#a-missing-returnvaluesonreply-is-accepted)) |  |
| REQ-ITEM-002 | `server/itemvalue.go` | `server/read_test.go`: `TestHandleRead_MalformedItemIsPerItemCondition`<br>`server/subscribe_test.go`: `TestHandleSubscribe_MalformedItemIsPerItemCondition`<br>`internal/subscription/push_test.go`: `TestPush_DuplicateItemRef_BothClientHandlesUpdated` | implemented |  |
| REQ-ERROR-013 | `server/itemvalue.go` | `server/auditfix_test.go`: `TestHandleRead_ReturnDiagnosticInfoAlwaysEmitsTheElement` | implemented |  |
| REQ-QUALITY-005 | `server/itemvalue.go` | `server/options_test.go`: `TestItemOptions_AreOffByDefault`<br>`server/readback_test.go`: `TestHandleWrite_ReadsTheItemsBack` | implemented |  |
| REQ-ITEM-003 | `server/itemvalue.go` | `server/options_test.go`: `TestItemOptions_AreOffByDefault` | implemented |  |
| REQ-TIME-002 | `server/deadline.go` | `server/options_test.go`: `TestHandleRead_RequestDeadlineAlreadyPassed_Faults`<br>`server/deadline_test.go`: `TestRequestDeadline_PassedAtReceipt`, `TestRequestDeadline_Subscribe` | implemented |  |
| REQ-TIME-004 | `server/deadline.go` | `server/deadline_test.go`: `TestRequestDeadline_DuringTheCall`, `TestRequestDeadline_DuringTheReadBack`, `TestInterruptedWrite_SaysWhatIsUnknown`<br>`server/valuecost_test.go`: `TestRead_RequestDeadlineBetweenValues` | implemented |  |
| REQ-TIME-005 | `server/handler.go` (`Config.RequestTimeout`) | `server/deadline_test.go`: `TestRequestTimeout_IsAFault` | implemented |  |
| REQ-REPLY-001 | `server/opcontext.go`, `server/cancel.go` | `server/getstatus_test.go`: `TestHandleGetStatus_RoundTrip`<br>`server/subscribe_test.go`: `TestHandleSubscriptionCancel_RoundTrip`<br>`server/wireformat_test.go`: `TestGoldenResponses` | implemented |  |
| REQ-TIME-001 | `server/opcontext.go` | `server/options_test.go`: `TestReplyTime_FollowsRcvTime`<br>`server/wireformat_test.go`: `TestGoldenResponses`<br>`internal/wire/replybase_test.go`: `TestWireTime_IsUTCMilliseconds` | implemented | Times are sent in UTC with milliseconds. |
| REQ-REPLY-002 | `server/handler.go`, `server/opcontext.go` | `server/handler_test.go`: `TestStatusFor_IncompleteBackendStatusIsRepairedAndLoggedOnce`<br>`server/results_test.go`: `TestInvalidServerState_IsTreatedAsFailed`<br>`server/subscription_wire_test.go`: `TestHandlePolledRefresh_ReportsTheStateAtReply` | implemented | An empty state is sent as `running`, an undefined one as `failed`. |
| REQ-SERVER-002 | `server/requiresfault.go` | `server/requiresfault_test.go`: `TestRequiresFault`<br>`server/dispatch_test.go`: `TestServeHTTP_ServerStateFailed_FaultsAllButGetStatus`, `TestServeHTTP_ServerStateSuspended_AllowsBrowse` | implemented | `Config.RequiresFault` can replace the rule. |

## Quality (§3.1.5)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-QUALITY-001 | `xmlda/quality.go`, `internal/wire/qualitycodec.go` | `internal/wire/qualitycodec_test.go`: `TestOPCQuality_DefaultsAndRoundTrip`, `TestOPCQuality_OnlyDefinedValues`<br>`server/quality_test.go`: `TestWrite_UndefinedQuality`, `TestUndefinedBackendQuality` | implemented |  |
| REQ-QUALITY-002 | `internal/wire/qualitycodec.go` | `internal/wire/qualitycodec_test.go`: `TestOPCQuality_GoodOmitsAttributesOnEncode`<br>`server/read_test.go`: `TestHandleRead_FailedItemReportsBadQuality` | implemented |  |
| REQ-QUALITY-006 | `internal/wire/qualitycodec.go` | `internal/wire/qualitycodec_test.go`: `TestOPCQuality_DefaultsAndRoundTrip` | implemented | `VendorField` is returned when it is not 0. |
| REQ-QUALITY-003 | `internal/quality/quality.go`, `server/itemvalue.go` | `internal/quality/quality_test.go`: `TestResolveValuePresence`<br>`server/quality_test.go`: `TestBadQuality_ReturnsOnlyALastKnownValue` | implemented |  |
| REQ-QUALITY-004 | `internal/quality/quality.go` | `internal/quality/quality_test.go`: `TestResolveValuePresence` | implemented | Which value is reasonable is the backend's. |
| REQ-QUALITY-007 | `server/write.go`, `backend.WriteRequestItem` | `server/write_test.go`: `TestHandleWrite_RequestReachesTheBackend` | implemented |  |

## Item properties (§3.1.10)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-PROPERTIES-003 | `xmlda/property.go` | `xmlda/property_test.go`: `TestStandardPropertyName`<br>`server/propertynames_test.go`: `TestPropertyNames_ReachTheBackendAndTheReply` | implemented |  |
| REQ-PROPERTIES-005 | `server/getproperties.go`, `server/browse.go` | `server/browse_test.go`: `TestToItemProperty_VendorProperty_NeverGetsStandardNamespace`<br>`server/propertynames_test.go`: `TestPropertyNames_ReachTheBackendAndTheReply` | implemented |  |
| REQ-PROPERTIES-010 | `server/browse.go` (`toItemProperty`) | `server/propertynames_test.go`: `TestPropertyNames_ReachTheBackendAndTheReply`<br>`internal/wire/itemproperty_test.go`: `TestItemProperty_RoundTrip`<br>`server/identity_test.go`: `TestHandleGetProperties_NamesWhatItAnswersFor` | implemented |  |
| REQ-PROPERTIES-006 | `backend.Property`, `backend/backendtest` | `backend/backendtest/review_test.go`: `TestSuite_CatchesAWrongDataType` | not applicable to a server library | Property values are the backend's data. `xmlda` has constants for the strings. The kit compares the property `dataType` with the value; it does not check the listed strings. |

## GetStatus (§3.2)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-STATUS-001 | `internal/wire/getstatus.go` | `internal/wire/getstatus_test.go`: `TestGetStatusRequest_RoundTrip`, `TestGetStatusRequest_RealFixture` | implemented |  |
| REQ-STATUS-002 | `server/getstatus.go` | `server/getstatus_test.go`: `TestHandleGetStatus_RoundTrip`<br>`server/wireformat_test.go`: `TestGoldenResponses` | implemented |  |
| REQ-STATUS-003 | `server/getstatus.go`, `server/handler.go` | `server/results_test.go`: `TestGetStatus_MissingStartTimeAndVersion` | implemented | The backend states the time; if it is zero, the server uses the creation time of its handler. |
| REQ-STATUS-006 | `server/getstatus.go` | `server/getstatus_test.go`: `TestHandleGetStatus_PassesVendorInfoOn`<br>`server/results_test.go`: `TestGetStatus_MissingStartTimeAndVersion` | not applicable to a server library | The content is the backend's; the server passes it on and logs a missing version. |
| REQ-STATUS-004 | `backend.ServerStatus`, `server/handler.go` | `server/getstatus_test.go`: `TestHandleGetStatus_RoundTrip`<br>`server/handler_test.go`: `TestValidateServerStatus_NamesEveryProblem` | implemented | A duty of the backend: `backend/backendtest` fails a backend without one; the server logs it and sends the reply without the element ([limitations](../limitations.md#locale-fallback-within-a-language)). |
| REQ-STATUS-005 | `server/getstatus.go` | `server/getstatus_test.go`: `TestHandleGetStatus_RoundTrip`<br>`server/wireformat_test.go`: `TestGoldenResponses` | implemented |  |
| REQ-STATUS-007 | `server/requiresfault.go` | `server/requiresfault_test.go`: `TestRequiresFault`<br>`server/dispatch_test.go`: `TestServeHTTP_ServerStateFailed_FaultsAllButGetStatus`<br>`server/results_test.go`: `TestInvalidServerState_IsTreatedAsFailed` | implemented |  |
| REQ-STATUS-008 | `server/getstatus.go`, `server/errors.go` | `server/panic_test.go`: `TestBackendPanic_EveryMethodIsContained`<br>`server/fault12_test.go`: `TestFault12_OnTheWire`<br>`server/requestfaults_test.go`: `TestBusy_AnswersInTheClientsVersion` | implemented |  |

## Read (§3.3)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-READ-001 | `server/read.go`, `internal/wire/itemparams.go` | `server/read_test.go`: `TestHandleRead_RequestReachesTheBackend`<br>`server/reqtype_test.go`: `TestReqType_BlankMeansCanonical` | implemented |  |
| REQ-READ-002 | `server/read.go` | `server/read_test.go`: `TestHandleRead_EmptyItemList_Faults` | implemented |  |
| REQ-READ-003 | `server/read.go` | `server/read_test.go`: `TestHandleRead_OrderPreservedAcrossMultipleItems`, `TestHandleRead_PartialSuccess` | implemented |  |
| REQ-READ-004 | `server/read.go`, `backend.ReadRequestItem` | `server/read_test.go`: `TestHandleRead_RequestReachesTheBackend` | implemented | Keeping to it is the backend's duty. |
| REQ-READ-007 | `server/itemvalue.go` | `server/readback_test.go`: `TestWriteOnlyItem`<br>`test/clientintegration/client_test.go`: `TestRealClient_WriteOnlyItem` | deviation: No `Value` is sent, instead of an `xsi:nil` one. ([limitations](../limitations.md#a-nil-value-is-sent-by-leaving-out-value)) |  |
| REQ-READ-005 | `server/read.go`, `backend.Result` | `server/read_test.go`: `TestHandleRead_PartialSuccess`<br>`server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry`<br>`server/reqtype_test.go`: `TestReqType_OutOfRange`<br>`server/limits_test.go`: `TestOverlongItemIdentifier_IsThatItemsOwnCondition`<br>`server/readback_test.go`: `TestWriteOnlyItem` | implemented | A backend sets any code per item and the server passes it on; see [error mapping](error-mapping.md). |
| REQ-READ-006 | `server/read.go`, `server/handler.go` | `server/read_test.go`: `TestHandleRead_ItemCountLimit`<br>`server/dispatch_test.go`: `TestServeHTTP_ServerStateFailed_FaultsAllButGetStatus`<br>`server/options_test.go`: `TestHandleRead_RequestDeadlineAlreadyPassed_Faults`<br>`server/errors_test.go`: `TestBackendErrorFault_ADR005Mapping` | implemented |  |

## Write (§3.4)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-WRITE-001 | `server/write.go` | `server/write_test.go`: `TestHandleWrite_ReturnValuesOnReply`<br>`server/readback_test.go`: `TestHandleWrite_ReadsTheItemsBack` | implemented |  |
| REQ-WRITE-002 | `server/write.go` | `server/write_test.go`: `TestHandleWrite_EmptyItemList_Faults` | implemented |  |
| REQ-WRITE-008 | `server/write.go` | `server/write_test.go`: `TestHandleWrite_MalformedValueIsPerItemCondition`<br>`server/quality_test.go`: `TestWrite_UndefinedQuality` | implemented |  |
| REQ-WRITE-009 | `server/readback.go` | `server/readback_test.go`: `TestHandleWrite_ReadsTheItemsBack`, `TestHandleWrite_CompleteOutcomeNeedsNoRead` | implemented | A backend that returns value, quality and time of the write saves the read. |
| REQ-WRITE-010 | `server/write.go` | `server/write_test.go`: `TestHandleWrite_ListLevelItemPath_AppliesToItemWithoutOwnPath` | implemented |  |
| REQ-WRITE-003 | `backend.Writer` | `server/write_test.go`: `TestHandleWrite_RequestReachesTheBackend`<br>`backend/backendtest/rules_test.go`: `TestSuite_CatchesEachBrokenRule`<br>`backend/backendtest/review_test.go`: `TestSuite_CatchesARefusedWriteThatChanges`<br>`backend/backendtest/qualifiers_test.go`: `TestSuite_QualifiersOfAWrite` | not applicable to a server library: delegated to the backend by contract | Writes are atomic in the data source. The server hands value, quality and timestamp to the backend in one item; `backend.WriteRequestItem` requires that all are applied or the item is refused with `E_NOTSUPPORTED`. The server itself refuses a quality or a timestamp without a value. The kit checks that a write of all three applies all or, refused, changes nothing. It also checks that an item takes a quality, a timestamp and both, or none of them (`WriteQualityAndTimestampAlike`). |
| REQ-WRITE-011 | `server/write.go` | `server/write_test.go`: `TestHandleWrite_WhatAnItemSupplies` | implemented |  |
| REQ-WRITE-012 | `server/readback.go` | `server/readback_test.go`: `TestWriteOnlyItem` | deviation: No `Value` is sent, instead of an `xsi:nil` one. ([limitations](../limitations.md#a-nil-value-is-sent-by-leaving-out-value)) |  |
| REQ-WRITE-016 | `backend.WriteRequestItem`, `server/write.go` | `server/write_test.go`: `TestHandleWrite_RequestReachesTheBackend`, `TestHandleWrite_WhatAnItemSupplies`<br>`backend/backendtest/qualifiers_test.go`: `TestSuite_QualifiersOfAWrite` | not applicable to a server library: delegated to the backend by contract | `backend.WriteRequestItem` requires that an item takes a quality and a timestamp, both and each alone, or neither. The kit's check `WriteQualityAndTimestampAlike` writes a quality, a timestamp and both, and fails if one is accepted and another is `E_NOTSUPPORTED`; the fields of a quality travel as one `xmlda.OPCQuality`, and the kit does not write them one by one. The example backend and the backend of the container tests take both. The server passes value, quality and timestamp on unchanged; a quality or a timestamp without a value it refuses itself with `E_NOTSUPPORTED`. |
| REQ-WRITE-017 | `server/write.go`, `backend.WriteRequestItem` | `backend/backendtest/qualifiers_test.go`: `TestSuite_QualifiersOfAWrite`<br>`examples/basic-server/memorybackend/badquality_test.go`: `TestWrite_QualityNotGood_KeepsTheValue`<br>`test/dockerintegration/plantbackend/badquality_test.go`: `TestWrite_QualityNotGood_KeepsTheValue` | not applicable to a server library: delegated to the backend by contract | `backend.WriteRequestItem` requires that a `Writer` which writes the quality ignores the value: it sets quality and timestamp, leaves the item's value, and does not check the type or range of the one sent. The kit's check `WriteBadQualityKeepsTheValue` writes a quality that is not good next to another value, and fails if the item takes that value or a clamped one, or if something changes but the quality does not; it does not judge a backend that refuses the quality. The example backend and the backend of the container tests set quality and timestamp and keep the value. The server passes value, quality and timestamp on unchanged; a value that is no literal of its type it refuses before that, with `E_BADTYPE`, or `E_RANGE` for a number out of range. |
| REQ-WRITE-013 | `server/write.go` | `server/write_test.go`: `TestHandleWrite_RequestReachesTheBackend` | implemented | The items reach the backend in one call, in order; the order of execution is the backend's. |
| REQ-WRITE-004 | `backend.Writer` | `backend/backendtest/late_test.go`: `TestSuite_CatchesAnItemWhoseTypeFollowsWhatIsWritten`<br>`examples/basic-server/memorybackend/correct_test.go`: `TestWrite_KeepsTheItemsType` | not applicable to a server library | The type of an item is the backend's, so it converts or refuses; the kit checks it. The server itself refuses a literal that does not fit its stated type (REQ-TYPE-009). |
| REQ-WRITE-014 | `backend/backend.go` | `backend/backendtest/backendtest_test.go`: `TestSuite_ChecksWritesInAnyLocale` | not applicable to a server library | Optional in the specification. The backend can read the locale; `ReqType` conversions of the server are locale independent. |
| REQ-WRITE-015 | `server/readback.go` | `server/readback_test.go`: `TestHandleWrite_ReturnedTypeIsTheWrittenOne` | deviation: A value that cannot be converted to the written type is sent in the type the backend has. ([limitations](../limitations.md#values-and-types)) |  |
| REQ-WRITE-005 | `server/write.go` | `server/results_test.go`: `TestHandleWrite_SuccessCodeKeepsValue`<br>`examples/basic-server/memorybackend/backend_test.go`: `TestWrite_OutOfRangeCounter_ClampsAndReportsOutcome` | implemented |  |
| REQ-WRITE-006 | `server/write.go`, `backend.Result` | `server/write_test.go`: `TestHandleWrite_ReadOnlyConfig_AccessDenied`, `TestHandleWrite_UnknownItem`<br>`server/reqtype_test.go`: `TestWrite_LiteralOutOfRange`<br>`server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry`<br>`server/results_test.go`: `TestHandleWrite_SuccessCodeKeepsValue` | implemented | `E_INVALIDITEMID` is the backend's to use; the server does not produce it. |
| REQ-WRITE-007 | `server/write.go` | `server/fault12_test.go`: `TestFault12_OnTheWire`<br>`server/faulttext_test.go`: `TestFaultText_IsLocalized`<br>`server/write_test.go`: `TestHandleWrite_ItemCountLimit`<br>`server/panic_test.go`: `TestBackendPanic_EveryMethodIsContained`<br>`server/requiresfault_test.go`: `TestRequiresFault` | implemented |  |

## Subscribe (§3.5)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-SUBSCRIPTION-001 | `server/subscribe.go` | `server/subscribe_test.go`: `TestHandleSubscribe_RoundTrip`<br>`server/auditfix_test.go`: `TestHandleSubscribe_ReturnValuesOnReplyFalseLeavesRItemListEmpty` | implemented |  |
| REQ-SUBSCRIPTION-020 | `server/subscribe.go` | `server/subscribe_test.go`: `TestHandleSubscribe_EmptyItemList_Faults` | implemented |  |
| REQ-SUBSCRIPTION-021 | `server/subscribe.go` | `server/subscribe_test.go`: `TestHandleSubscribe_MalformedItemIsPerItemCondition` | implemented |  |
| REQ-SUBSCRIPTION-022 | `internal/subscription/create.go` | `server/initialvalue_test.go`: `TestHandlePolledRefresh_FirstOneHasTheInitialValues`<br>`server/auditfix_test.go`: `TestHandleSubscribe_ReturnValuesOnReplyFalseLeavesRItemListEmpty` | implemented | The first refresh carries them. |
| REQ-SUBSCRIPTION-023 | `server/subscribe.go`, `server/itemvalue.go` | `server/nilvalue_test.go`: `TestNilValue_IsLeftOut` | deviation: No `Value` is sent. ([limitations](../limitations.md#a-nil-value-is-sent-by-leaving-out-value)) |  |
| REQ-SUBSCRIPTION-024 | `server/subscribe.go` | `server/auditfix_test.go`: `TestHandleSubscribe_ReturnValuesOnReplyFalseLeavesRItemListEmpty` | implemented |  |
| REQ-SUBSCRIPTION-002 | `internal/subscription/create.go` | `internal/subscription/create_test.go`: `TestCreate_PartiallyValid_SubscriptionCreated`<br>`server/subscribe_test.go`: `TestHandleSubscribe_AllInvalid_EmptyHandle`, `TestHandleSubscribe_AllItemsMalformed_EmptyHandle` | implemented |  |
| REQ-SUBSCRIPTION-025 | `internal/subscription/manager.go` (`newHandle`) | `internal/subscription/handle_test.go`: `TestHandle_Is128BitsOfCryptoRand`, `TestHandle_NoneFollowsFromAnother`, `TestHandle_WithoutRandomnessThereIsNone` | implemented | Every `Subscribe` gets a handle of its own, 128 random bits from `crypto/rand`. A handle is not bound to a client's identity: whoever holds it can use it ([limitations](../limitations.md#subscriptions)). |
| REQ-SUBSCRIPTION-015 | `internal/subscription/create.go` | `internal/subscription/create_test.go`: `TestCreate_PingRateZero_ResolvesToDefault` | implemented | The default is `DefaultSubscriptionPingRate` (60 s). |
| REQ-SUBSCRIPTION-013 | `internal/subscription/reaper.go` | `internal/subscription/reaper_test.go`: `TestReaper_AbandonsSubscriptionPastGracePeriod`, `TestReaper_DoesNotAbandonActivelyPolledSubscription`, `TestReaper_DoesNotReapDuringPolledRefresh`<br>`internal/subscription/putback_test.go`: `TestPolledRefreshFunc_OnlyAnAnswerKeepsTheSubscription` | implemented | It is ended after the ping rate times `ReapGraceMultiplier` (2). |
| REQ-SUBSCRIPTION-026 | `internal/subscription/create.go` | `server/subscription_wire_test.go`: `TestHandleSubscribe_UnsupportedRateDoesNotClaimBadQuality`<br>`server/samplingrate_test.go`: `TestHandleSubscribe_SamplingRateZeroIsTheFastest` | implemented | The code replaces a success code of the backend on that item. |
| REQ-SUBSCRIPTION-027 | `server/subscribe.go`, `backend.Result` | `server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry`<br>`server/subscribe_test.go`: `TestHandleSubscribe_UnconvertibleReqTypeIsBadType`<br>`server/auditfix_test.go`: `TestHandleSubscribe_DeadbandOutOfRangeIsRejected`<br>`server/deadline_test.go`: `TestRequestDeadline_Subscribe` | implemented |  |
| REQ-SUBSCRIPTION-028 | `server/subscribe.go` | `server/subscribe_test.go`: `TestHandleSubscribe_TooManySubscriptions_LimitFault`, `TestHandleSubscribe_AfterBeginShutdown_ServerStateFault`<br>`server/deadline_test.go`: `TestRequestDeadline_Subscribe`<br>`server/panic_test.go`: `TestBackendPanic_EveryMethodIsContained`<br>`server/requiresfault_test.go`: `TestRequiresFault` | implemented |  |

## SubscriptionPolledRefresh (§3.6)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-REFRESH-001 | `internal/subscription/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_EmptyHandleList_ErrNoSubscription` | implemented | The fault is `E_NOSUBSCRIPTION`. |
| REQ-REFRESH-002 | `server/refresh.go` | `server/deadline_test.go`: `TestRequestDeadline_PolledRefresh`, `TestRequestDeadline_PolledRefreshDuringTheStatusFetch` | implemented |  |
| REQ-SUBSCRIPTION-006 | `internal/subscription/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_ReturnAllItems_IgnoresWaitTime`, `TestPolledRefresh_ReturnAllItemsIncludesBufferedValues`, `TestPolledRefresh_NoHoldTime_ReturnsImmediately` | implemented |  |
| REQ-REFRESH-003 | `internal/subscription/refresh.go` | `server/oversize_test.go`: `TestPolledRefresh_ReturnAllItemsWithoutRoomForAll`<br>`server/subscription_wire_test.go`: `TestHandlePolledRefresh_OverflowMarksTheAffectedItem` | implemented |  |
| REQ-REFRESH-004 | `server/refresh.go` | `internal/wire/subscriptionpolledrefresh_test.go`: `TestSubscriptionPolledRefreshResponse_NoChangesMeansNoEntry`<br>`server/subscribe_test.go`: `TestHandlePolledRefresh_Immediate`<br>`server/wireformat_test.go`: `TestGoldenResponses` | implemented |  |
| REQ-SUBSCRIPTION-008 | `internal/subscription/refresh.go`, `server/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_InvalidHandleMixedWithValid`<br>`server/subscribe_test.go`: `TestHandlePolledRefresh_InvalidHandle` | implemented |  |
| REQ-REFRESH-005 | `server/refresh.go` | `server/subscription_wire_test.go`: `TestHandlePolledRefresh_InvalidHandleHasAnErrorsEntry` | implemented |  |
| REQ-SUBSCRIPTION-009 | `internal/subscription/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_OverlappingCalls_EBusy`, `TestPolledRefresh_DisjointHandles_NoFalseBusy`<br>`server/undelivered_test.go`: `TestPolledRefresh_UndeliveredChangesAreNotLost` | implemented |  |
| REQ-REFRESH-006 | `internal/subscription/poll.go` | `server/subscription_wire_test.go`: `TestHandlePolledRefresh_FailedPollIsReported`<br>`server/backendcodes_test.go`: `TestHandlePolledRefresh_CodesOfPushedChanges` | implemented |  |
| REQ-REFRESH-007 | `server/refresh.go`, `backend.Result` | `server/subscription_wire_test.go`: `TestHandlePolledRefresh_FailedPollIsReported`, `TestHandlePolledRefresh_OverflowMarksTheAffectedItem`<br>`server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry` | implemented |  |
| REQ-REFRESH-008 | `server/refresh.go` | `server/subscribe_test.go`: `TestHandlePolledRefresh_InvalidHandle`, `TestHandlePolledRefresh_HoldTimeBeyondMaxWait_StrictRejects`, `TestHandlePolledRefresh_TooManyHandles_LimitFault`, `TestHandlePolledRefresh_RequestContextCancelled_ServerStateFault`<br>`server/deadline_test.go`: `TestRequestDeadline_PassedAtReceipt_WhateverTheState` | implemented |  |

## SubscriptionCancel (§3.7)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-SUBSCRIPTION-010 | `internal/subscription/manager.go`, `internal/subscription/refresh.go` | `internal/subscription/refresh_test.go`: `TestPolledRefresh_CancelOneOfSeveral`, `TestPolledRefresh_CancelMidHold_UnblocksImmediately`, `TestPolledRefresh_CancelledMidHoldReportsInvalidHandle`<br>`internal/subscription/shutdown_test.go`: `TestCancel_StopsPendingPollTimer` | implemented |  |
| REQ-SUBSCRIPTION-011 | `server/cancel.go`, `internal/wire/subscriptioncancel.go` | `internal/wire/subscriptioncancel_test.go`: `TestSubscriptionCancelResponse_NoReplyBase`<br>`server/subscribe_test.go`: `TestHandleSubscriptionCancel_RoundTrip`<br>`server/wireformat_test.go`: `TestGoldenResponses` | implemented |  |
| REQ-SUBSCRIPTION-014 | `server/cancel.go` | `server/subscribe_test.go`: `TestHandleSubscriptionCancel_RoundTrip`<br>`internal/subscription/create_test.go`: `TestCancel_Idempotent` | implemented | See [open questions](open-questions.md). |
| REQ-SUBSCRIPTION-029 | `server/cancel.go` | `server/panic_test.go`: `TestBackendPanic_EveryMethodIsContained`<br>`server/fault12_test.go`: `TestFault12_OnTheWire`<br>`server/limits_test.go`: `TestOverlongRequestString_Faults`<br>`server/requiresfault_test.go`: `TestRequiresFault` | implemented | `E_SERVERSTATE` occurs in the state `failed`. |

## Browse (§3.8)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-BROWSE-001 | `server/browse.go`, `backend.Browser` | `server/addressspace_test.go`: `TestHandleBrowse_RequestReachesTheBackend`<br>`server/browse_test.go`: `TestHandleBrowse_RoundTrip` | implemented | The server passes the level to the backend; the elements of the level are the backend's. |
| REQ-BROWSE-003 | `server/browse.go` | `server/addressspace_test.go`: `TestHandleBrowse_MoreElementsAndContinuationPoint`, `TestHandleBrowse_RequestReachesTheBackend`<br>`server/browse_test.go`: `TestHandleBrowse_ClampsToMaxBrowseElements`<br>`examples/basic-server/memorybackend/browse_wire_test.go`: `TestBrowse_ElementsCanBeReadAndPaged` | implemented | The server also limits a page to `MaxBrowseElements` (5000). |
| REQ-BROWSE-002 | `server/continuation.go` | `server/continuation_test.go`: `TestContinuationToken_ChangedFilterInvalidates`, `TestContinuationToken_ForgedCursorIsRejected`<br>`server/browse_test.go`: `TestHandleBrowse_ContinuationPointMismatch`, `TestHandleBrowse_ContinuationPointSameFilters` | implemented |  |
| REQ-BROWSE-015 | `server/browse.go`, `backend.BrowseResult` | `server/addressspace_test.go`: `TestHandleBrowse_MoreElementsAndContinuationPoint` | implemented | The position is the backend's; the server wraps it. A page with more elements than asked for is cut, and then has no continuation point. |
| REQ-BROWSE-009 | `server/browse.go` | `server/browse_test.go`: `TestHandleBrowse_InvalidFilterIsRejected`, `TestHandleBrowse_AbsentFilterReachesBackendAsAll` | implemented |  |
| REQ-BROWSE-004 | `backend.Browser` | `backend/backendtest/dev_test.go`: `TestSuite_CatchesAnIgnoredItemFilter`<br>`examples/basic-server/memorybackend/backend_test.go`: `TestBrowse_FilterBranch_OnlyElementsWithChildren`, `TestBrowse_FilterItem_OnlyActionableItems` | not applicable to a server library | Filtering is the backend's; the kit checks it and the example backend implements it. |
| REQ-BROWSE-010 | `server/browse.go`, `backend.BrowseRequest` | `server/addressspace_test.go`: `TestHandleBrowse_RequestReachesTheBackend`<br>`examples/basic-server/memorybackend/correct_test.go`: `TestBrowse_ElementNameFilter_DAFormat` | not applicable to a server library | The server passes both to the backend, which applies them. |
| REQ-BROWSE-007 | `server/browse.go` | `server/addressspace_test.go`: `TestHandleBrowse_AllPropertiesOverrideNames`, `TestHandleBrowse_RequestReachesTheBackend` | implemented |  |
| REQ-BROWSE-011 | `server/browse.go` | `server/addressspace_test.go`: `TestHandleBrowse_ValuesOnlyIfRequested` | implemented |  |
| REQ-BROWSE-012 | `server/browse.go` | `server/browse_test.go`: `TestHandleBrowse_ReportsPropertyErrors`<br>`server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry` | implemented |  |
| REQ-BROWSE-005 | `internal/wire/browse.go` | `internal/wire/browse_test.go`: `TestBrowseElement_RequiredBoolsAlwaysEmitted`<br>`server/browse_test.go`: `TestHandleBrowse_RoundTrip` | implemented |  |
| REQ-BROWSE-013 | `server/browse.go`, `backend.BrowseElement` | `internal/wire/browse_test.go`: `TestBrowseElement_HintNode` | implemented | An element whose `Ref` is nil has neither. |
| REQ-BROWSE-014 | `server/browse.go`, `backend.BrowseElement` | `server/browse_test.go`: `TestHandleBrowse_RoundTrip`<br>`server/identity_test.go`: `TestHandleBrowse_NamesElementsAsTheBackendDid`<br>`examples/basic-server/memorybackend/browse_wire_test.go`: `TestBrowse_ElementsCanBeReadAndPaged` | implemented |  |
| REQ-BROWSE-006 | `server/browse.go` | `server/browse_test.go`: `TestHandleBrowse_EmptyResultIsSuccess` | implemented |  |
| REQ-BROWSE-008 | `server/browse.go`, `backend.Error` | `server/backendcodes_test.go`: `TestHandleBrowse_FaultCodesOfTheBackend`<br>`server/browse_test.go`: `TestHandleBrowse_InvalidFilterIsRejected`, `TestHandleBrowse_ContinuationPointMismatch` | implemented |  |

## GetProperties (§3.9)

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-PROPERTIES-001 | `server/getproperties.go` | `server/addressspace_test.go`: `TestHandleGetProperties_RequestReachesTheBackend`<br>`server/getproperties_test.go`: `TestHandleGetProperties_EchoesRequestLevelItemPath` | implemented |  |
| REQ-PROPERTIES-007 | `server/getproperties.go` | `server/addressspace_test.go`: `TestHandleGetProperties_RequestReachesTheBackend`<br>`server/getproperties_test.go`: `TestHandleGetProperties_UnknownPropertyName_IgnoredWhenReturnAllProperties` | implemented |  |
| REQ-PROPERTIES-002 | `server/getproperties.go` | `server/getproperties_test.go`: `TestHandleGetProperties_UnknownItem`<br>`server/limits_test.go`: `TestOverlongItemIdentifier_IsThatItemsOwnCondition`<br>`server/wireformat_test.go`: `TestGoldenResponses` | implemented |  |
| REQ-PROPERTIES-008 | `server/getproperties.go` | `server/getproperties_test.go`: `TestHandleGetProperties_UnknownPropertyName_InvalidPID`<br>`server/results_test.go`: `TestHandleGetProperties_PropertyConditionsAppearInErrors` | implemented |  |
| REQ-PROPERTIES-011 | `server/getproperties.go` | `server/wireformat_test.go`: `TestGoldenResponses`<br>`server/getproperties_test.go`: `TestHandleGetProperties_EchoesRequestLevelItemPath`<br>`server/identity_test.go`: `TestHandleGetProperties_NamesWhatItAnswersFor` | implemented |  |
| REQ-PROPERTIES-004 | `server/getproperties.go`, `backend.Result` | `server/backendcodes_test.go`: `TestHandleGetProperties_ItemCodesOfTheBackend`<br>`server/errorslist_test.go`: `TestEveryResultIDHasItsErrorsEntry`<br>`server/results_test.go`: `TestHandleGetProperties_PropertyConditionsAppearInErrors` | implemented |  |
| REQ-PROPERTIES-009 | `server/getproperties.go` | `server/panic_test.go`: `TestBackendPanic_EveryMethodIsContained`<br>`server/fault12_test.go`: `TestFault12_OnTheWire`<br>`server/requiresfault_test.go`: `TestRequiresFault` | implemented |  |

## Implementation rules that are not in the specification

| ID | Code | Tests | Status | Note |
|---|---|---|---|---|
| REQ-LIMITS-001 | `server/config.go`, `server/limits.go` | `server/read_test.go`: `TestHandleRead_ItemCountLimit`<br>`server/dispatch_test.go`: `TestServeHTTP_BodyTooLarge`<br>`server/config_test.go`: `TestConfig_WithDefaults_ZeroMeansDefault_NegativeMeansUnlimited`<br>`server/limits_test.go`: `TestMaxResponseBytes_EveryOperationFaultsInsteadOfGrowing` | implemented |  |
| REQ-CONFIG-001 | `server/config.go` | `internal/subscription/create_test.go`: `TestCreate_PingRateZero_ResolvesToDefault` | implemented |  |
