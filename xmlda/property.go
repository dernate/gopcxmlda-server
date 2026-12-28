package xmlda

// PropertyID identifies a standard OPC item property (§3.1.10, pp.38-42).
type PropertyID int

// Standard property IDs. 9-99 and 109-199 are reserved for future OPC
// use; 300-399 are reserved for OPC Alarms & Events (REQ-PROPERTIES-003).
const (
	PropDataType     PropertyID = 1
	PropValue        PropertyID = 2
	PropQuality      PropertyID = 3
	PropTimestamp    PropertyID = 4
	PropAccessRights PropertyID = 5
	PropScanRate     PropertyID = 6
	PropEUType       PropertyID = 7
	PropEUInfo       PropertyID = 8

	PropEngineeringUnits PropertyID = 100
	PropDescription      PropertyID = 101
	PropHighEU           PropertyID = 102
	PropLowEU            PropertyID = 103
	PropHighIR           PropertyID = 104
	PropLowIR            PropertyID = 105
	PropCloseLabel       PropertyID = 106
	PropOpenLabel        PropertyID = 107
	PropTimeZone         PropertyID = 108
)

// AccessRights values for the standard accessRights property (ID 5).
//
// §3.1.10 p.40 does not merely suggest these spellings: "string – one of
// the following valid values must be used". A backend that answers
// "read-write" or "RW" is emitting a property a conforming client cannot
// interpret, so the four legal values are named here rather than left to
// each backend to spell for itself.
const (
	AccessRightsUnknown      = "unknown"
	AccessRightsReadable     = "readable"
	AccessRightsWritable     = "writable"
	AccessRightsReadWritable = "readWritable"
)

// EUType values for the standard euType property (ID 7), constrained the
// same way as AccessRights (§3.1.10 p.40). "enumerated" is what makes
// euInfo (ID 8) meaningful: it declares that the item's numeric values
// index the array of strings euInfo carries.
const (
	EUTypeNoEnum     = "noEnum"
	EUTypeAnalog     = "analog"
	EUTypeEnumerated = "enumerated"
)

var standardPropertyLocalNames = map[PropertyID]string{
	PropDataType:         "dataType",
	PropValue:            "value",
	PropQuality:          "quality",
	PropTimestamp:        "timestamp",
	PropAccessRights:     "accessRights",
	PropScanRate:         "scanRate",
	PropEUType:           "euType",
	PropEUInfo:           "euInfo",
	PropEngineeringUnits: "engineeringUnits",
	PropDescription:      "description",
	PropHighEU:           "highEU",
	PropLowEU:            "lowEU",
	PropHighIR:           "highIR",
	PropLowIR:            "lowIR",
	PropCloseLabel:       "closeLabel",
	PropOpenLabel:        "openLabel",
	PropTimeZone:         "timeZone",
}

// StandardPropertyName returns the QName (in the OPC XML-DA namespace)
// for a standard property ID, or the zero QName if id is not one of the
// standard IDs defined above.
func StandardPropertyName(id PropertyID) QName {
	local, ok := standardPropertyLocalNames[id]
	if !ok {
		return QName{}
	}
	return QName{Space: Namespace, Local: local}
}
