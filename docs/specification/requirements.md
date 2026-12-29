# Requirements

The requirements of the OPC XML-DA 1.0 specification for a server, one per row, in the order of the [specification](../OPCDataAccessXMLSpecification.pdf). Page numbers are those printed in its footer. A row that rests on SOAP and not on this specification names the SOAP version and section in place of a page. Where and how each requirement is met, and by which test, is in the [traceability matrix](traceability-matrix.md) under the same ID. IDs are stable and also appear in code comments.

Priority: **M** required of a server, **S** recommended, **O** optional.


## Messages, namespaces, transport (§2.1, §2.2, §4)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-NS-001 | p.10, p.83 | M | Request and response elements of all operations are in the namespace `http://opcfoundation.org/webservices/XMLDA/1.0/` (document/literal SOAP binding). |
| REQ-NS-002 | p.10 | M | Namespaces are identified by their URI, never by the prefix, also for prefixes inside attribute values (`xsi:type`, `ReqType`). |
| REQ-TRANSPORT-001 | p.10 | M | Messages are carried in the body of a SOAP envelope (SOAP 1.1). |
| REQ-TRANSPORT-002 | p.80 | M | The transport is HTTP. |
| REQ-TRANSPORT-003 | pp.97-99 | M | A request is accepted with the `SOAPAction` of the WSDL (namespace plus operation name); the operation is identified from the body. |
| REQ-TRANSPORT-004 | SOAP 1.1 §3; SOAP 1.2 Part 1 §5 | M | A message has no document type declaration; a request that has one, or another markup declaration, is refused. |
| REQ-TRANSPORT-005 | SOAP 1.1 §4.1.2; SOAP 1.2 Part 1 §2.8 | M | An Envelope of an unknown namespace is a `VersionMismatch` fault. |
| REQ-TRANSPORT-006 | SOAP 1.1 §4; SOAP 1.2 Part 1 §5 | M | `Header` and `Body` are those of the Envelope's namespace; a request has a `Body`. |

## Localization (§2.4)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-TIME-003 | p.11 | S | A request can name a `LocaleID`; the server should set `RevisedLocaleID` to the locale actually used if it differs from the requested one. |
| REQ-LOCALE-001 | p.11 | M | Without a `LocaleID` the server uses its default locale and returns it as `RevisedLocaleID`. |
| REQ-LOCALE-002 | p.11 | O | The invariant locale (empty string) is distinct from a missing `LocaleID`. |
| REQ-LOCALE-003 | p.11 | S | An unsupported locale is matched without the country; if nothing matches, the default locale is used. |
| REQ-LOCALE-004 | p.10 | O | The locale of a request applies to localized data of the reply. |

## Data management (§2.5): long poll, sampling rate, deadband, buffering, timestamps

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-SUBSCRIPTION-004 | pp.62-63 | M | One `SubscriptionPolledRefresh` can name several `ServerSubHandles`; hold and wait apply once to the call. |
| REQ-SUBSCRIPTION-005 | pp.13-14, pp.62-63 | M | Nothing is returned before `HoldTime`; after it the server waits up to `WaitTime` and returns at once when there is a change; without one, not before both have passed. |
| REQ-SUBSCRIPTION-016 | p.62 | M | Without `HoldTime`, `WaitTime` is ignored and the refresh is answered at once. |
| REQ-SUBSCRIPTION-017 | p.62 | M | A `HoldTime` that has passed counts as reached. |
| REQ-SUBSCRIPTION-018 | p.37, p.66 | S | A `HoldTime` further ahead than the server allows is refused with `E_INVALIDHOLDTIME`. |
| REQ-SAMPLING-001 | p.16, p.57 | M | The rate of an item is its own `RequestedSamplingRate`, else that of the list, else a default. |
| REQ-SAMPLING-002 | pp.15-16 | M | A requested rate of 0 asks for the fastest practical rate and is not the same as a missing rate. |
| REQ-SAMPLING-003 | p.15, pp.17, 59-60 | M | The reply states the rate the server supports as `RevisedSamplingRate` of an item: the requested rate, or the fastest supported one if the requested one is faster. |
| REQ-SAMPLING-004 | p.17 | M | `RevisedSamplingRate` of the list is the requested list rate if that is slower than the fastest supported rate of the items, else, also without a requested rate, that fastest rate (or a default). |
| REQ-SUBSCRIPTION-019 | pp.15-17, p.20 | M | An item is sampled at its revised rate and each item keeps its own rate. |
| REQ-DEADBAND-001 | p.17, p.57 | M | A deadband is a percentage of the full engineering unit range (`highEU` - `lowEU`); smaller changes are neither kept nor returned. |
| REQ-DEADBAND-002 | p.57 | M | A deadband lies between 0 and 100; 0 is the default. |
| REQ-DEADBAND-003 | p.57 | M | The deadband applies only to analog (integer and floating point) values; values of other types are reported on every change. |
| REQ-DEADBAND-004 | p.57 | M | For an array the deadband is tested per element, and a change of any element reports the array. |
| REQ-SUBSCRIPTION-003 | pp.56-57 | M | `RequestedSamplingRate`, `EnableBuffering`, `Deadband` and `ReqType` of a `Subscribe` are hierarchical: the item overrides the list. |
| REQ-BUFFER-001 | p.17, p.65 | M | Without buffering, at most one value per item is returned by a refresh: the latest. |
| REQ-BUFFER-002 | p.18, p.65 | M | With buffering, a refresh returns the changes since the last one, in order of time per item. |
| REQ-BUFFER-003 | p.18 | M | Unchanged values are neither buffered nor returned, unless `ReturnAllItems` is set. |
| REQ-BUFFER-005 | p.12 | M | A refresh returns every change of value and/or quality since the previous one. |
| REQ-SUBSCRIPTION-007 | p.18, p.65 | M | A full buffer drops the oldest values and keeps the latest changed value of each item. |
| REQ-BUFFER-004 | p.65 | M | The reply sets `DataBufferOverflow` when values were lost, and the affected items are marked with `S_DATAQUEUEOVERFLOW`. |
| REQ-TIMESTAMP-001 | p.19 | M | An item with an array value has one timestamp for all elements. |
| REQ-TIMESTAMP-002 | p.19, pp.31-32 | S | `Timestamp` is the time the device obtained value and quality, if available, or else the time the server updated or validated them in its cache. |
| REQ-SUBSCRIPTION-012 | pp.19-20 | M | Timestamps of refreshed values follow the tables of §2.5.5: a sampled item carries the time of the check that found the value, an exception based item the time of the change; with `ReturnAllItems`, unchanged items carry the current time. |

## Faults and result codes (§2.6, §3.1.9)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-ERROR-001 | p.21 | M | An operation that fails as a whole returns a SOAP fault whose code is a code of this specification, and no results. |
| REQ-ERROR-006 | p.21 | M | A badly formatted request is a fault. |
| REQ-ERROR-007 | p.21 | M | A request without a required attribute is a fault. |
| REQ-ERROR-008 | p.21 | S | The text of a fault is in the requested locale. |
| REQ-ERROR-009 | p.21 | M | A backend or internal failure without a more specific code is `E_FAIL`. |
| REQ-ERROR-002 | pp.21-22 | M | A condition of one item or property is a `ResultID`; without one there is no abnormal condition, and the other items are served. |
| REQ-ERROR-010 | pp.21, 32 | M | With a critical error (`E_`) the value of an item may not be useful, with a success code (`S_`) it is useful (p.21). The server sends no value and the quality `bad` for the former, as the quality table has it for a bad value (p.32). |
| REQ-ERROR-003 | p.22, p.38, pp.49, 54, 60, p.65 | M | The reply lists every result code used once in `Errors`, as `OPCError` with `ID` and `Text`; there are `Errors` only if items contain result codes or, in a refresh, a server handle was invalid. |
| REQ-ERROR-011 | p.37 | M | Every `OPCError` has a `Text`. |
| REQ-ERROR-015 | p.37 | M | The encoding of the `Text` of an `OPCError` is based on the `LocaleID`. |
| REQ-ERROR-004 | p.34, p.38 | M | `ReturnErrorText` (default true) switches the `Errors` elements; with `false` no `OPCError` is returned. |
| REQ-ERROR-012 | p.69, p.76 | M | For `Browse` and `GetProperties`, `ReturnErrorText` is false by default. |
| REQ-ERROR-005 | pp.22, 37-38 | M | The standard codes are in the OPC XML-DA namespace; a vendor code is in a vendor namespace and starts with `E_` or `S_`. |
| REQ-ERROR-014 | pp.22, 38 | M | Vendors use the standard codes where the specification names them. |

## Data types (§2.7, Appendix B)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-TYPE-001 | pp.23-24 | M | The simple types `string`, `boolean`, `float`, `double`, `decimal`, `long`, `int`, `short`, `byte`, the unsigned integers, `base64Binary`, `dateTime`, `time`, `date`, `duration` and `QName` are supported in both directions. |
| REQ-TYPE-009 | p.23, p.53 | M | The data types are a subset of those of XML Schema (p.23); a value that cannot be converted is `E_BADTYPE` (p.53). The server therefore accepts for a type only its literals. |
| REQ-TYPE-002 | p.24, p.31 | M | `time` and `date` are sent as `dateTime` and `duration` as `string`, with `ValueTypeQualifier` naming the type; both this form and the direct type are understood. |
| REQ-TYPE-010 | p.31 | M | `ValueTypeQualifier` on a value of another type is ignored. |
| REQ-TYPE-007 | p.24 | O | Servers may support values of types other than those the specification lists. |
| REQ-TYPE-005 | p.24 | S | Enumerated items are described with the properties `euType` and `euInfo`; OPC recommends against XML Schema enumerations. |
| REQ-TYPE-011 | p.24 | O | An enumeration value is returned as string or as integer according to the requested type, by default as string. |
| REQ-TYPE-003 | pp.24-25, pp.87-89 | M | Arrays are the named `ArrayOf<X>` types with one child element per value, including empty arrays. |
| REQ-TYPE-004 | p.25, p.89 | M | `ArrayOfAnyType` holds values of mixed types, nested arrays and nil elements. |
| REQ-TYPE-012 | p.25 | M | There is no `ArrayOfUnsignedByte`; arrays of unsigned bytes are `base64Binary`. |
| REQ-TYPE-014 | p.23 | M | `decimal` supports at least the range of the VT_CY type. |
| REQ-TYPE-015 | p.24 | M | The name of a `QName` value is a valid XML element name and its namespace a valid URI. |
| REQ-TYPE-008 | pp.49, 52, 60, 89 | M | A value can be absent: the text asks for an `xsi:nil` value (pp.49, 52, 60), and the array types with nillable elements allow nil elements (p.89). |

## Security (§2.8) and compliance (§2.9)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-SECURITY-001 | pp.25-26 | M | Security is that of the transport (HTTPS); the protocol has no authentication of its own. |
| REQ-SECURITY-002 | p.26 | S | Writing can be disabled for the whole server. |
| REQ-SECURITY-003 | p.26 | O | Access can be restricted per user and item. |
| REQ-COMPLIANCE-001 | p.26 | O | The OPC Foundation will develop a compliance test suite. |

## Common request and reply parts (§3, §3.1)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-SERVER-001 | p.27 | M | The server implements GetStatus, Read, Write, Subscribe, SubscriptionPolledRefresh, SubscriptionCancel, Browse and GetProperties. |
| REQ-HIER-001 | p.27 | M | A hierarchical attribute of a lower level overrides the higher one, and an omitted one is inherited. |
| REQ-NULL-001 | p.28 | M | For string attributes, a missing value and an empty one mean the same, except that an empty `ItemPath` of an item overrides the list's. |
| REQ-NULL-002 | p.28 | M | An empty attribute of another type counts as missing. |
| REQ-TYPE-006 | p.29 | M | A value is returned in the requested `ReqType`, else the item has `E_BADTYPE`, or `E_RANGE` for a value out of range. |
| REQ-TYPE-013 | p.29 | M | A blank, missing or `anyType` `ReqType` returns the canonical type. |
| REQ-ITEM-001 | p.30 | M | `ItemName` is a required attribute of an item. |
| REQ-ITEM-002 | p.30, p.31 | M | `ClientItemHandle` of the request is returned with the item. |
| REQ-ERROR-013 | p.31, p.34 | M | With `ReturnDiagnosticInfo` every item has `DiagnosticInfo`, blank if there is nothing to say; by default there is none. |
| REQ-QUALITY-005 | p.32, p.34 | M | A `Timestamp` is returned only if `ReturnItemTime` is set. |
| REQ-ITEM-003 | p.34 | M | `ItemName` and `ItemPath` are returned only if `ReturnItemName` / `ReturnItemPath` are set. |
| REQ-TIME-002 | p.34 | M | A `RequestDeadline` not later than the time of receipt fails the request with `E_TIMEDOUT`. |
| REQ-TIME-004 | p.34 | M | A `RequestDeadline` that passes during processing gives `E_TIMEDOUT` to the items not processed. |
| REQ-TIME-005 | p.34 | M | A time limit of the system fails the whole request. |
| REQ-REPLY-001 | pp.35-36 | M | `ClientRequestHandle` is returned as sent. |
| REQ-TIME-001 | p.36 | M | `RcvTime` is the time of receipt and `ReplyTime` the time of the reply; both are always present. |
| REQ-REPLY-002 | p.36 | M | `ServerState` is always present, is one of the six values of the schema, and is the current state. |
| REQ-SERVER-002 | p.21 | S | In the state `failed` the server should reject every operation but `GetStatus` with a fault; in `suspended` and `noConfig`, `Read`, `Write` and `Subscribe` (`E_SERVERSTATE`). |

## Quality (§3.1.5)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-QUALITY-001 | p.30, p.86 | M | `QualityField` (default `good`), `LimitField` (default `none`) and `VendorField` (unsigned byte, default 0); only the values of the schema. |
| REQ-QUALITY-002 | p.32 | M | A good value may omit `QualityField`; bad and uncertain qualities state it. |
| REQ-QUALITY-006 | p.32 | M | `LimitField` is returned whenever it is not `none`. |
| REQ-QUALITY-003 | pp.32-33 | M | A bad quality comes without a value, except the last known value with `badLastKnownValue`. |
| REQ-QUALITY-004 | p.32 | M | An uncertain quality comes with a value. |
| REQ-QUALITY-007 | p.32, p.52 | M | Quality and timestamp written by a client reach the server's data source. |
| REQ-QUALITY-008 | p.33 | M | A bad quality without a last known value comes without a `Timestamp`. |

## Item properties (§3.1.10)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-PROPERTIES-003 | pp.40-42 | M | The standard properties with the IDs 1-8 and 100-108 are known by their names. |
| REQ-PROPERTIES-005 | p.39 | M | A vendor property is qualified with a vendor namespace, and a client can ask for it by that name. |
| REQ-PROPERTIES-010 | p.39 | M | A returned property has a qualified `Name` and a `Description`, and, if it can be read, written or subscribed to, the `ItemPath` and `ItemName` that identify it. |
| REQ-PROPERTIES-012 | p.24 | M | Property names are QNames: equal only if name and namespace are equal. |
| REQ-PROPERTIES-006 | pp.40-42 | M | The value of a standard property has the data type of the table, and `accessRights` and `euType` one of the listed strings. |
| REQ-PROPERTIES-013 | p.41 | M | `highEU`, `lowEU`, `highIR` and `lowIR` are present only for analog data, `closeLabel` and `openLabel` only for discrete data. |
| REQ-PROPERTIES-014 | pp.40, 42 | M | The property IDs 9-99, 109-199 and 300-399 are reserved; a vendor does not use them. |

## GetStatus (§3.2)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-STATUS-001 | p.43 | M | The request has the optional attributes `LocaleID` and `ClientRequestHandle`. |
| REQ-STATUS-002 | p.44 | M | The reply has a `ReplyBase` and a `Status`. |
| REQ-STATUS-003 | p.45 | M | `StartTime` is the time the server started and stays the same. |
| REQ-STATUS-006 | p.45 | M | `ProductVersion` contains major, minor and build number; `VendorInfo` and `StatusInfo` describe the server. |
| REQ-STATUS-004 | p.45 | M | `SupportedLocaleIDs` lists at least one locale. |
| REQ-STATUS-005 | p.45 | M | `SupportedInterfaceVersions` lists at least one version: `XML_DA_Version_1_0`. |
| REQ-STATUS-007 | p.21 | M | `GetStatus` answers in every server state. |
| REQ-STATUS-008 | p.45 | M | The faults are `E_FAIL` and `E_OUTOFMEMORY`. |

## Read (§3.3)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-READ-001 | p.48 | M | `ItemPath`, `ReqType` and `MaxAge` are hierarchical. |
| REQ-READ-002 | p.47 | M | At least one item is required, else `E_FAIL`. |
| REQ-READ-003 | p.49 | M | The reply has one entry per item, in the order of the request. |
| REQ-READ-004 | p.47, p.48 | M | `MaxAge` states how old a value may be; missing or 0 asks for a reading of the device. |
| REQ-READ-007 | p.49 | M | A write-only item is `E_WRITEONLY` and has no readable value. |
| REQ-READ-005 | pp.49-50 | M | Item codes: `E_ACCESS_DENIED`, `E_BADTYPE`, `E_INVALIDITEMNAME`, `E_INVALIDITEMPATH`, `E_RANGE`, `E_TIMEDOUT`, `E_UNKNOWNITEMNAME`, `E_UNKNOWNITEMPATH`, `E_WRITEONLY` and vendor codes. |
| REQ-READ-006 | p.50 | M | Faults: `E_FAIL`, `E_OUTOFMEMORY`, `E_SERVERSTATE`, `E_TIMEDOUT`. |

## Write (§3.4)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-WRITE-001 | p.51, p.54 | M | Values are returned only if `ReturnValuesOnReply` is set, and never for a failed item. |
| REQ-WRITE-002 | p.51 | M | At least one item is required, else `E_FAIL`. |
| REQ-WRITE-008 | p.51 | M | Each item is written or has an error, and the reply keeps the order of the items. |
| REQ-WRITE-009 | p.51, p.52 | M | The returned value, quality and time are those of a read after all writes. |
| REQ-WRITE-010 | p.52 | M | `ItemPath` is hierarchical. |
| REQ-WRITE-003 | p.52 | M | Value, quality and timestamp of an item are written together or not at all. |
| REQ-WRITE-011 | p.52 | M | A client can supply a subset of time and quality, and only that is written. A combination that cannot be written is `E_NOTSUPPORTED` and nothing is written. |
| REQ-WRITE-012 | p.52 | M | A write-only item is `E_WRITEONLY` in a reply that was to return its value. |
| REQ-WRITE-016 | p.52 | M | A server supports writing none of time, `QualityField`, `LimitField` and `VendorField`, or all of them per item. |
| REQ-WRITE-017 | p.52 | M | With a quality other than good, the value written "will be ignored by the server". |
| REQ-WRITE-013 | p.53 | S | Physical writes keep the order of the items as much as possible. |
| REQ-WRITE-004 | p.53 | M | A value that cannot be converted to the type of the item is `E_BADTYPE`. |
| REQ-WRITE-014 | p.53 | M | Strings may be converted according to the locale; a server that does not support localized conversion, or the locale named, returns `E_BADTYPE`. |
| REQ-WRITE-015 | p.54 | M | The data type of a returned value shall match the data type of the value that was written. |
| REQ-WRITE-018 | p.52 | M | A value returned by a `Write` comes with its `QualityField`, and `LimitField` and `VendorField` as appropriate. |
| REQ-WRITE-005 | p.37, p.55 | M | A value that was clamped is reported with `S_CLAMP`, and the write succeeds. |
| REQ-WRITE-006 | pp.54-55 | M | Item codes: `E_ACCESS_DENIED`, `E_BADTYPE`, `E_INVALIDITEMID`, `E_INVALIDITEMNAME`, `E_INVALIDITEMPATH`, `E_NOTSUPPORTED`, `E_RANGE`, `E_READONLY`, `E_TIMEDOUT`, `E_UNKNOWNITEMNAME`, `E_UNKNOWNITEMPATH`, `E_WRITEONLY`, `S_CLAMP` and vendor codes. |
| REQ-WRITE-007 | p.55 | M | Faults: `E_FAIL`, `E_OUTOFMEMORY`, `E_SERVERSTATE`, `E_TIMEDOUT`. |

## Subscribe (§3.5)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-SUBSCRIPTION-001 | p.56, p.57 | M | `ReturnValuesOnReply` states whether the reply carries the values. |
| REQ-SUBSCRIPTION-020 | p.56 | M | At least one item is required, else `E_FAIL`. |
| REQ-SUBSCRIPTION-021 | p.58 | M | The reply keeps the order of the items. |
| REQ-SUBSCRIPTION-022 | p.57 | M | With `ReturnValuesOnReply="false"` the server must not deliver any item values in the `SubscribeResponse`. |
| REQ-SUBSCRIPTION-023 | p.60 | M | A value the server does not have at `Subscribe` is an `xsi:nil` value. |
| REQ-SUBSCRIPTION-024 | p.60 | M | Items with an error are returned also with `ReturnValuesOnReply="false"`; without errors the list is then empty. |
| REQ-SUBSCRIPTION-002 | p.60 | M | A subscription is created if at least one item is valid; else the item errors are returned with an empty `ServerSubHandle`. |
| REQ-SUBSCRIPTION-025 | p.59 | M | `ServerSubHandle` is specific to the client that made the request. |
| REQ-SUBSCRIPTION-015 | p.57 | M | With a `SubscriptionPingRate` of 0 or none, the server chooses the time itself. |
| REQ-SUBSCRIPTION-013 | p.14, p.57 | O | The server may end a subscription that was not refreshed for longer than the ping rate after the last reply (p.14); it may also check for the client at a faster rate (p.57). |
| REQ-SUBSCRIPTION-026 | p.37, p.60 | M | A requested rate that is not supported is `S_UNSUPPORTEDRATE`; the item is subscribed. |
| REQ-SUBSCRIPTION-027 | pp.60-61 | M | Item codes: `E_ACCESS_DENIED`, `E_BADTYPE`, `E_INVALIDITEMNAME`, `E_INVALIDITEMPATH`, `E_RANGE`, `E_TIMEDOUT`, `E_UNKNOWNITEMNAME`, `E_UNKNOWNITEMPATH`, `E_WRITEONLY`, `S_UNSUPPORTEDRATE` and vendor codes. |
| REQ-SUBSCRIPTION-028 | p.61 | M | Faults: `E_FAIL`, `E_OUTOFMEMORY`, `E_SERVERSTATE`, `E_TIMEDOUT`. |

## SubscriptionPolledRefresh (§3.6)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-REFRESH-001 | p.62 | M | At least one handle is required. |
| REQ-REFRESH-002 | p.62 | M | Only a `RequestDeadline` not later than the time of receipt applies; afterwards `HoldTime` and `WaitTime` control. |
| REQ-SUBSCRIPTION-006 | p.63 | M | `ReturnAllItems` returns all items after `HoldTime`, ignoring `WaitTime` and whether they changed; else only changes are returned. |
| REQ-REFRESH-003 | p.62, p.64 | M | Subscriptions and their items keep the order of the request. |
| REQ-REFRESH-004 | p.65 | M | Each subscription with data has one `RItemList` with its `SubscriptionHandle`; without changes there is none. |
| REQ-SUBSCRIPTION-008 | p.64, p.66 | M | Invalid handles are listed in `InvalidServerSubHandles`; if none is valid the fault is `E_NOSUBSCRIPTION`. |
| REQ-REFRESH-005 | p.65 | M | `Errors` also has an entry when a handle was invalid. |
| REQ-SUBSCRIPTION-009 | p.37, p.65 | M | A second refresh of a subscription while one is in progress is `E_BUSY`. |
| REQ-REFRESH-006 | p.65 | M | An item that can no longer be read is reported with its result code. |
| REQ-REFRESH-007 | p.65 | M | Item codes: `E_ACCESS_DENIED`, `E_BADTYPE`, `E_RANGE`, `E_UNKNOWNITEMNAME`, `E_UNKNOWNITEMPATH`, `S_DATAQUEUEOVERFLOW` and vendor codes. |
| REQ-REFRESH-008 | pp.65-66 | M | Faults: `E_BUSY`, `E_NOSUBSCRIPTION`, `E_FAIL`, `E_INVALIDHOLDTIME`, `E_OUTOFMEMORY`, `E_SERVERSTATE`, `E_TIMEDOUT`. |

## SubscriptionCancel (§3.7)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-SUBSCRIPTION-010 | p.67 | M | A cancelled subscription ends: processing for it is cancelled and its handle is invalid afterwards. A refresh waiting on it goes on for the others, returns at once if it was the last, and lists the cancelled handles as invalid. |
| REQ-SUBSCRIPTION-011 | p.68 | M | The reply has only `ClientRequestHandle`, no `ReplyBase`. |
| REQ-SUBSCRIPTION-014 | p.68 | M | Cancelling an unknown or cancelled handle is answered without a fault (a reading: the specification defines no code for it). |
| REQ-SUBSCRIPTION-029 | p.68 | M | Faults: `E_FAIL`, `E_OUTOFMEMORY`, `E_SERVERSTATE`. |

## Browse (§3.8)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-BROWSE-001 | p.69, p.71 | M | A `Browse` returns one level: the top without `ItemPath` and `ItemName`, else below the named element. |
| REQ-BROWSE-003 | p.70, p.72 | M | No more than `MaxElementsReturned` elements are returned (missing or 0: no limit of the client); `MoreElements` is always present and true if there are more. |
| REQ-BROWSE-002 | p.70 | M | A `ContinuationPoint` continues the same browse; with other filters it is `E_INVALIDCONTINUATIONPOINT`. |
| REQ-BROWSE-015 | p.70 | M | A server that supports continuation points returns one if there is more than `MaxElementsReturned` allows. |
| REQ-BROWSE-009 | p.70 | M | `BrowseFilter` is `all` (default), `branch` or `item`. |
| REQ-BROWSE-004 | pp.70-71 | M | The filter selects elements according to the table of `IsItem` and `HasChildren`. |
| REQ-BROWSE-010 | p.70 | M | `ElementNameFilter` (in the format of DA 2.0 and 3.0) and `VendorFilter` are applied. |
| REQ-BROWSE-007 | p.70 | M | With `ReturnAllProperties` the server must return all properties, and `PropertyNames` is ignored; else the named ones. |
| REQ-BROWSE-011 | p.70 | M | With `ReturnPropertyValues` the server must return the property values in addition to the names; without it none are sent. |
| REQ-BROWSE-012 | p.73 | M | Errors of element properties are listed in `Errors`. |
| REQ-BROWSE-016 | p.74 | M | Property codes of `Browse`: `E_INVALIDPID`, `E_WRITEONLY` and vendor codes. |
| REQ-BROWSE-005 | p.73 | M | `IsItem` and `HasChildren` are always present; `HasChildren` may be true if unknown. |
| REQ-BROWSE-013 | p.73 | O | An element can be a hint: `IsItem` without `ItemPath` and `ItemName`. |
| REQ-BROWSE-014 | p.73 | M | A `BrowseElement` has a `Name` to show, and `ItemPath` and `ItemName` that identify it in later requests. |
| REQ-BROWSE-006 | p.73 | M | A level without children or a filter without match is an empty result, not an error. |
| REQ-BROWSE-008 | p.74 | M | Faults: `E_FAIL`, `E_INVALIDCONTINUATIONPOINT`, `E_INVALIDFILTER`, `E_INVALIDITEMNAME`, `E_INVALIDITEMPATH`, `E_OUTOFMEMORY`, `E_SERVERSTATE`, `E_TIMEDOUT`, `E_UNKNOWNITEMNAME`, `E_UNKNOWNITEMPATH`. |

## GetProperties (§3.9)

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-PROPERTIES-001 | pp.76-77 | M | The request names items (`ItemPath`, `ItemName`) and optionally `PropertyNames`; `ItemPath` of the request applies to items without one. |
| REQ-PROPERTIES-007 | p.77 | M | `ReturnAllProperties` ignores `PropertyNames`; values are returned only with `ReturnPropertyValues`. |
| REQ-PROPERTIES-002 | p.78 | M | The reply has one `PropertyList` per item, in order; an unknown or invalid item has a `ResultID` on its list. |
| REQ-PROPERTIES-008 | p.78 | M | A property that cannot be returned has its own `ResultID`, and its code is listed in `Errors`. |
| REQ-PROPERTIES-011 | p.78 | M | A `PropertyList` returns the `ItemName` and `ItemPath` of its item. |
| REQ-PROPERTIES-004 | pp.78-79 | M | Codes: `E_FAIL`, `E_INVALIDITEMNAME`, `E_INVALIDITEMPATH`, `E_INVALIDPID`, `E_UNKNOWNITEMPATH`, `E_UNKNOWNITEMNAME`, `E_WRITEONLY` and vendor codes. |
| REQ-PROPERTIES-009 | p.79 | M | Faults: `E_FAIL`, `E_OUTOFMEMORY`, `E_SERVERSTATE`, `E_TIMEDOUT`. |

## Implementation rules that are not in the specification

| ID | Page | Priority | Requirement |
|---|---|---|---|
| REQ-LIMITS-001 | - | - | Requests, subscriptions, replies and memory are limited, with defaults for every limit (`server.Config`). |
| REQ-CONFIG-001 | - | - | `Config.DefaultSubscriptionPingRate` is the ping rate used for 0. |
