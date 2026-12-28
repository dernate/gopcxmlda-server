# Data types

How the data types of the specification (§2.7, pp. 23-25; Appendix B) appear in package `xmlda`, what the
server writes for them and what it accepts. Deviations are listed in [limitations](../limitations.md).

## Simple types

A value is an `xmlda.Value`. Its `Kind()` is `xmlda.KindScalar`, `Type()` is the `xmlda.ScalarType`
(`xmlda.TypeInt` and so on) and `TypeName()` the qualified name in `xsi:type`. A getter returns an
`*xmlda.TypeError` for a value of another type; a getter does not convert (that is `ConvertTo`, below).

The OPC Variant column is the mapping of §2.7.1 (pp. 23-24).

| `xsi:type` | OPC Variant | Constructor | Getter | Go type |
|---|---|---|---|---|
| `xsd:string` | VT_BSTR | `NewString` | `StringValue` | `string` |
| `xsd:boolean` | VT_BOOL | `NewBool` | `Bool` | `bool` |
| `xsd:float` | VT_R4 | `NewFloat32` | `Float32` | `float32` |
| `xsd:double` | VT_R8 | `NewFloat64` | `Float64` | `float64` |
| `xsd:decimal` | VT_CY | `NewDecimalValue` | `Decimal` | `xmlda.Decimal` (the digits as text) |
| `xsd:long` | VT_I8 | `NewInt64` | `Int64` | `int64` |
| `xsd:int` | VT_I4 | `NewInt32` | `Int32` | `int32` |
| `xsd:short` | VT_I2 | `NewInt16` | `Int16` | `int16` |
| `xsd:byte` | VT_I1 | `NewInt8` | `Int8` | `int8` |
| `xsd:unsignedLong` | VT_UI8 | `NewUint64` | `Uint64` | `uint64` |
| `xsd:unsignedInt` | VT_UI4 | `NewUint32` | `Uint32` | `uint32` |
| `xsd:unsignedShort` | VT_UI2 | `NewUint16` | `Uint16` | `uint16` |
| `xsd:unsignedByte` | VT_UI1 | `NewUint8` | `Uint8` | `uint8` |
| `xsd:base64Binary` | array of VT_UI1 | `NewBytes` | `Bytes` | `[]byte` |
| `xsd:dateTime` | VT_DATE | `NewDateTime` | `Time` | `time.Time` |
| `xsd:time` | VT_DATE | `NewTime` | `Time` | `time.Time` (the date is ignored) |
| `xsd:date` | VT_DATE | `NewDate` | `Time` | `time.Time` (the time of day is ignored) |
| `xsd:duration` | VT_BSTR | `NewDuration` (checks the literal) | `Duration` | `string` |
| `xsd:QName` | - | `NewQNameValue` | `QNameValue` | `xmlda.QName` |

One more type has a kind of its own: `OPCQuality` in the OPC XML-DA namespace (`xmlda.KindQuality`,
`NewQualityValue`, getter `Quality`), the data type of the standard property `quality` (§3.1.10, p. 40).
It is written with the attributes `QualityField`, `LimitField` and `VendorField`.

### What the server writes

| Type | Form on the wire |
|---|---|
| `boolean` | `true`, `false` |
| integers | decimal digits |
| `float`, `double` | the shortest number that identifies the value (`100`, `0.1`, `1e+21`); `NaN`, `INF`, `-INF` |
| `decimal` | the digits the value holds (`2.50` stays `2.50`) |
| `base64Binary` | base64 |
| `dateTime` | UTC with milliseconds: `2026-01-02T10:00:00.000Z` |
| `time` | as `dateTime` with `ValueTypeQualifier="xsd:time"`, on the date `1899-12-30`, with the value's time zone or none |
| `date` | as `dateTime` with `ValueTypeQualifier="xsd:date"`, at `00:00:00`, with the value's time zone or none |
| `duration` | as `string` with `ValueTypeQualifier="xsd:duration"` |

`ValueTypeQualifier` is an attribute of an item (§2.7.1, p. 24). The value of a property and an element of
`ArrayOfAnyType` have no such attribute, so there `time`, `date` and `duration` keep their own `xsi:type`.

Time zones:

- A `dateTime` is converted to UTC when it is sent. A `time.Time` in `xmlda.NoTimezone` is sent with its
  clock reading and `Z`.
- A `time` or `date` keeps its time zone. In `xmlda.NoTimezone` it is sent without one.

A value that cannot be sent makes the item `E_FAIL` and is logged: for example a string that is not valid
XML text (`xmlda.ValidText`), a date or `dateTime` before the year 1, or a type name that is none.
`Value.CheckEncodable` makes the same check.

### What the server accepts

A value in a request has to be a literal of its `xsi:type` as XML Schema defines it. White space around it
is ignored, except in a `string`. Otherwise the item is `E_BADTYPE`, or `E_RANGE` for a number that does
not fit the type, and nothing is written for it.

- `boolean`: `true`, `false`, `1`, `0`; also `true` and `false` in any letter case. `T` and `F` are refused.
- `float`, `double`: the literals of XML Schema; also `nan`, `inf` and `infinity` in any letter case, the
  infinities with an optional sign. `1e39` for a `float` is `E_RANGE`.
- integers: digits with an optional sign (`+007` is 7).
- `decimal`: no exponent. The literal is kept as it is.
- `dateTime`: with or without a time zone, `24:00:00` included. Without one it is taken for UTC.
- `time`, `date`: with or without a time zone. Without one the `time.Time` is in `xmlda.NoTimezone`.
- A `dateTime` or `date` with a year of more than four digits, or a negative year, is refused, although
  XML Schema has such years.
- `time`, `date`, `duration`: both as their own `xsi:type` and in the form with `ValueTypeQualifier`.
- `QName`: the prefix has to be declared.

## Arrays

An array is a `Value` of `xmlda.KindArray`: `xmlda.NewArrayValue(array)`, and `Value.Array()` returns the
`xmlda.Array`. `Array.ElemType()`, `Array.Len()` and `Array.TypeName()` describe it. On the wire each
element is a child element named after its type (Appendix B, p. 88).

| `xsi:type` | Constructor | Getter |
|---|---|---|
| `ArrayOfByte` | `NewInt8Array` | `Int8s` |
| `ArrayOfShort` | `NewInt16Array` | `Int16s` |
| `ArrayOfUnsignedShort` | `NewUint16Array` | `Uint16s` |
| `ArrayOfInt` | `NewInt32Array` | `Int32s` |
| `ArrayOfUnsignedInt` | `NewUint32Array` | `Uint32s` |
| `ArrayOfLong` | `NewInt64Array` | `Int64s` |
| `ArrayOfUnsignedLong` | `NewUint64Array` | `Uint64s` |
| `ArrayOfFloat` | `NewFloat32Array` | `Float32s` |
| `ArrayOfDecimal` | `NewDecimalArray` | `Decimals` |
| `ArrayOfDouble` | `NewFloat64Array` | `Float64s` |
| `ArrayOfBoolean` | `NewBoolArray` | `Bools` |
| `ArrayOfString` | `NewStringArray`, `NewNullableStringArray` | `Strings`, `NullableStrings` |
| `ArrayOfDateTime` | `NewDateTimeArray` | `DateTimes` |
| `ArrayOfAnyType` | `NewAnyArray` | `Any` |

- Elements follow the same rules as simple values. One bad element refuses the whole value.
- An array can be empty.
- A nil element is possible in `ArrayOfString` and `ArrayOfAnyType` only.
- `ArrayOfAnyType` can hold arrays. How deep they nest is limited by `server.Config.MaxElementDepth` (default 64), which
  counts every level of the request document, the envelope included: in a `Write`, `Value` is the sixth level,
  so 58 levels of `anyType` inside it fit, and one more makes the whole request a fault.
- There is no `ArrayOfUnsignedByte` (§2.7.3, p. 25): use `base64Binary`.

## No value (nil)

`xmlda.NewNil(typeName)` is a value that says there is none; `Value.IsNil()` reports it. The server sends
such a value of an item or property by leaving out the `Value` element
([limitations](../limitations.md#a-nil-value-is-sent-by-leaving-out-value)). Inside an `ArrayOfAnyType` it
writes `xsi:nil="true"`.

A request can contain `<Value xsi:nil="true"/>`. The backend gets the nil value, of type `xsd:anyType` if
there is no `xsi:type`. A `Value` without `xsi:type` and without `xsi:nil` is `E_BADTYPE`, unless
`ValueTypeQualifier` names the type.

An item without any `Value` is different from a value that is the empty string, zero or an empty array.

## Other types

A value of a type that has no Go type here has `Kind()` `xmlda.KindUnknown`. `Value.Raw()` returns its
content as `xmlda.RawValue`, and the value can be passed on unchanged.

- Vendor types are passed through. Their content is not checked. A backend cannot construct one with
  content ([limitations](../limitations.md#values-and-types)).
- These built-in types of XML Schema are passed through if the content is a literal of the type:
  `anySimpleType`, `gYearMonth`, `gYear`, `gMonthDay`, `gDay`, `gMonth`, `hexBinary`, `anyURI`,
  `normalizedString`, `token`, `language`, `NMTOKEN`, `NMTOKENS`, `Name`, `NCName`, `integer`,
  `nonPositiveInteger`, `negativeInteger`, `nonNegativeInteger`, `positiveInteger`. `anyType` is passed
  through without a check of its content beyond well-formed XML.
- `ENTITY`, `ENTITIES`, `NOTATION`, `ID`, `IDREF` and `IDREFS` are refused: a message cannot guarantee that
  a single value of one is valid.
- Any other name in the namespace of XML Schema or of OPC XML-DA is `E_BADTYPE`.

## Conversions (`ReqType`)

With `ReqType` (§3.1.3, p. 29) a client asks for another type. The server converts with
`Value.ConvertTo`, which a backend can use for writes too. A missing or blank `ReqType`, `anyType`, and
the type the value has already, return the value as it is.

| From \ to | numeric | `boolean` | `string` | `dateTime`, `time`, `date`, `duration` |
|---|---|---|---|---|
| numeric | yes | yes | yes | no |
| `boolean` | yes | - | yes | no |
| `string` | yes | yes | - | yes |
| `dateTime`, `time`, `date`, `duration` | no | no | yes | no |
| `base64Binary`, `QName` | no | no | no | no |

"Numeric" is the integer types, `float`, `double` and `decimal`. Arrays, qualities, nil values and vendor
types are not converted.

- To an integer: rounded to the nearest, halfway to even (2.5 gives 2, 3.5 gives 4). `NaN`, `INF` and
  results that do not fit are out of range.
- To `float` or `double`: the nearest value; a finite number that would become infinite is out of range.
- `float`, `double` to `decimal`: the shortest number that identifies the value. `NaN` and `INF` are out
  of range.
- Numeric to `boolean`: 0 is false, other numbers are true; `NaN` is out of range. `boolean` to numeric:
  1 and 0.
- To `string`: the literal of the value. A `float` or `double` has an exponent only if its magnitude is
  below 0.0001 or at least 1e21. A `dateTime` is in UTC with milliseconds.
- From `string`: the text has to be a literal of the target type, apart from white space around it. For
  `boolean` only `true`, `false`, `1`, `0`. A `dateTime` without a time zone is taken for UTC.
- Strings do not depend on the locale.

A conversion that does not exist gives `E_BADTYPE` (`xmlda.ErrNotConvertible`), a value out of range
`E_RANGE` (`xmlda.ErrValueOutOfRange`).

## Enumerations

The specification describes enumerated items with the properties `euType` and `euInfo`, not with XML
Schema enumerations (§2.7.2, p. 24). The server does not map between the names and the numbers of an
enumeration: a backend returns one of the two.
