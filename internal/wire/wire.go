// Package wire is the first step of moving the messages out of package xmlda:
// for now it only names what is still there.
package wire

import "github.com/dernate/gopcxmlda-server/xmlda"

type (
	BrowseElement                          = xmlda.BrowseElement
	BrowseRequest                          = xmlda.BrowseRequest
	BrowseResponse                         = xmlda.BrowseResponse
	Document                               = xmlda.Document
	DocumentError                          = xmlda.DocumentError
	DocumentLimits                         = xmlda.DocumentLimits
	DocumentTooLargeError                  = xmlda.DocumentTooLargeError
	Errors                                 = xmlda.Errors
	GetPropertiesRequest                   = xmlda.GetPropertiesRequest
	GetPropertiesResponse                  = xmlda.GetPropertiesResponse
	GetStatusRequest                       = xmlda.GetStatusRequest
	GetStatusResponse                      = xmlda.GetStatusResponse
	ItemDecodeError                        = xmlda.ItemDecodeError
	ItemIdentifier                         = xmlda.ItemIdentifier
	ItemParams                             = xmlda.ItemParams
	ItemProperty                           = xmlda.ItemProperty
	ItemValue                              = xmlda.ItemValue
	ItemValueList                          = xmlda.ItemValueList
	NamespaceTooLongError                  = xmlda.NamespaceTooLongError
	OPCError                               = xmlda.OPCError
	Operation                              = xmlda.Operation
	PropertyReplyList                      = xmlda.PropertyReplyList
	QualityElement                         = xmlda.QualityElement
	ReadItemList                           = xmlda.ReadItemList
	ReadRequest                            = xmlda.ReadRequest
	ReadRequestItem                        = xmlda.ReadRequestItem
	ReadResponse                           = xmlda.ReadResponse
	ReplyBase                              = xmlda.ReplyBase
	RequestOptions                         = xmlda.RequestOptions
	Status                                 = xmlda.Status
	SubscribeItemList                      = xmlda.SubscribeItemList
	SubscribeItemValue                     = xmlda.SubscribeItemValue
	SubscribeReplyItemList                 = xmlda.SubscribeReplyItemList
	SubscribeRequest                       = xmlda.SubscribeRequest
	SubscribeRequestItem                   = xmlda.SubscribeRequestItem
	SubscribeResponse                      = xmlda.SubscribeResponse
	SubscriptionCancelRequest              = xmlda.SubscriptionCancelRequest
	SubscriptionCancelResponse             = xmlda.SubscriptionCancelResponse
	SubscriptionPolledRefreshReplyItemList = xmlda.SubscriptionPolledRefreshReplyItemList
	SubscriptionPolledRefreshRequest       = xmlda.SubscriptionPolledRefreshRequest
	SubscriptionPolledRefreshResponse      = xmlda.SubscriptionPolledRefreshResponse
	TooManyItemsError                      = xmlda.TooManyItemsError
	ValueElement                           = xmlda.ValueElement
	WriteItemList                          = xmlda.WriteItemList
	WriteRequest                           = xmlda.WriteRequest
	WriteResponse                          = xmlda.WriteResponse
)

const (
	DefaultMaxElementDepth    = xmlda.DefaultMaxElementDepth
	DefaultMaxNamespaceLength = xmlda.DefaultMaxNamespaceLength
	InterfaceVersion10        = xmlda.InterfaceVersion10
	XSINamespace              = xmlda.XSINamespace
)

var (
	ClientErrorText           = xmlda.ClientErrorText
	DeclareAncestorNamespaces = xmlda.DeclareAncestorNamespaces
	Decode                    = xmlda.Decode
	DedupeErrors              = xmlda.DedupeErrors
	IdentifyOperation         = xmlda.IdentifyOperation
	ItemDiagnosticFor         = xmlda.ItemDiagnosticFor
	ItemResultIDFor           = xmlda.ItemResultIDFor
	MergeItemParams           = xmlda.MergeItemParams
	NewDocument               = xmlda.NewDocument
	NewDocumentLimited        = xmlda.NewDocumentLimited
	NewDocumentWithCharset    = xmlda.NewDocumentWithCharset
	NewDocumentWithLimits     = xmlda.NewDocumentWithLimits
	ResponseNamespaces        = xmlda.ResponseNamespaces
)
