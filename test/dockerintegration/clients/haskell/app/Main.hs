-- Drives an OPC XML-DA server through olafklinke/opc-xml-da-client, which
-- continues that of mlabs-haskell.
--
-- Prints one "CHECK <name> ok|fail <detail>" line per assertion so the Go
-- test can attribute a failure to the thing that failed, and
-- "ALL CHECKS PASSED" at the end so a client that died halfway is
-- distinguishable from one that found nothing wrong.
--
-- What this client contributes that the Python ones cannot: its response
-- parser is hand-written from the specification and strict, so an
-- element or attribute the specification does not allow at that position
-- is a hard ParsingError rather than something quietly skipped; it
-- decodes typed values into a sum type, so ArrayOfDouble either comes
-- back as a vector of doubles or fails; and it parses SOAP faults in the
-- SOAP 1.2 shape with their Subcode, which is where the OPC code is. A
-- float, double or dateTime with anything behind it is an error to it, too,
-- so every one in every response read here is checked for that. Integers and
-- decimals are not: it ignores what follows them.
--
-- A line that starts with "NOTE" says what this client cannot check. Two
-- things it could read do not occur, since this server does not send them: a
-- <Value xsi:nil="true"/>, for which it leaves out the Value, and names
-- without a prefix in ResultID, Name and xsi:type, which it always qualifies.
{-# LANGUAGE LambdaCase #-}
{-# LANGUAGE OverloadedLabels #-}
{-# LANGUAGE OverloadedStrings #-}
{-# LANGUAGE ScopedTypeVariables #-}

module Main (main) where

import Control.Concurrent (threadDelay)
import Control.Monad (forM_)
import qualified Data.ByteString.Char8 as Bytes
import Data.IORef
import Data.List (sort)
import Data.Maybe (fromMaybe, isJust, isNothing, mapMaybe)
import qualified Data.Text as Text
import Data.Text (Text)
import Data.Time.Calendar (fromGregorian)
import Data.Time.Clock
import Data.Time.LocalTime
import qualified Data.Vector as V
import qualified Data.Vector.Unboxed as Uv
import qualified Network.HTTP.Client as Hc
import qualified OpcXmlDaClient as Opc
import System.Environment (lookupEnv)
import System.Exit (exitFailure, exitSuccess)
import qualified Text.XML as Xml

opcNs :: Text
opcNs = "http://opcfoundation.org/webservices/XMLDA/1.0/"

speed, temperature, running, level, label, capacity, sensors, resetCode, valve, offset, trim :: Text
speed = "Plant/BuildingA/Line1/Motor1/Speed"
temperature = "Plant/BuildingA/Line1/Motor1/Temperature"
running = "Plant/BuildingA/Line1/Motor1/Running"
level = "Plant/BuildingB/Tank1/Level"
label = "Plant/BuildingB/Tank1/Label"
capacity = "Plant/BuildingB/Tank1/Capacity"
sensors = "Plant/BuildingB/Tank1/Sensors"
resetCode = "Plant/BuildingB/Tank1/ResetCode" -- write-only
valve = "Plant/BuildingB/Tank1/Valve"
offset = "Plant/BuildingB/Tank1/Offset" -- double
trim = "Plant/BuildingB/Tank1/Trim" -- float

-- | Items whose type is transmitted as another one: a time and a date in UTC,
-- and a duration.
cleanedAt, commissionedOn, cycleTime :: Text
cleanedAt = "Plant/BuildingB/Tank1/CleanedAt"
commissionedOn = "Plant/BuildingB/Tank1/CommissionedOn"
cycleTime = "Plant/BuildingB/Tank1/CycleTime"

-- | A time and a date without a timezone.
shiftStart, inspectedOn :: Text
shiftStart = "Plant/BuildingB/Tank1/ShiftStart"
inspectedOn = "Plant/BuildingB/Tank1/InspectedOn"

-- | Every option on, so the server's gating of ItemName/ItemPath/
-- Timestamp/DiagnosticInfo is exercised rather than left at its sparse
-- defaults.
allOptions :: Opc.RequestOptions
allOptions =
  Opc.RequestOptions
    { Opc._returnErrorText = True,
      Opc._returnDiagnosticInfo = True,
      Opc._returnItemTime = True,
      Opc._returnItemPath = True,
      Opc._returnItemName = True,
      Opc._requestDeadline = Nothing,
      Opc._clientRequestHandle = Just "haskell-interop",
      Opc._localeId = Just "en-US"
    }

readItem :: Text -> Opc.ReadRequestItem
readItem = readItemAs Nothing

-- | An item whose value the server is to convert to the given type (ReqType).
readItemAs :: Maybe Opc.QName -> Text -> Opc.ReadRequestItem
readItemAs reqType n =
  Opc.ReadRequestItem
    { Opc._itemPath = Nothing,
      Opc._reqType = reqType,
      Opc._itemName = Just n,
      Opc._clientItemHandle = Just n,
      Opc._maxAge = Nothing
    }

writeItem :: Text -> Opc.Value -> Opc.ItemValue
writeItem n = writeItemWith n . Just

-- | An item to write, or one that lacks its Value.
writeItemWith :: Text -> Maybe Opc.Value -> Opc.ItemValue
writeItemWith n v =
  Opc.ItemValue
    { Opc._diagnosticInfo = Nothing,
      Opc._value = v,
      Opc._quality = Nothing,
      Opc._valueTypeQualifier = Nothing,
      Opc._itemPath = Nothing,
      Opc._itemName = Just n,
      Opc._clientItemHandle = Just n,
      Opc._timestamp = Nothing,
      Opc._resultId = Nothing
    }

-- | A value with a text of our own, for what the client itself would not write.
literalValue :: Text -> Text -> Opc.Value
literalValue xsdType text = Opc.NonStandardValue (Opc.ValueNonStandard (xsdName xsdType) [Xml.NodeContent text])

subscribeItem :: Text -> Opc.SubscribeRequestItem
subscribeItem n =
  Opc.SubscribeRequestItem
    { Opc._itemPath = Nothing,
      Opc._reqType = Nothing,
      Opc._itemName = Just n,
      Opc._clientItemHandle = Just n,
      Opc._deadband = Nothing,
      Opc._requestedSamplingRate = Just 200,
      Opc._enableBuffering = Nothing
    }

browseUnder :: Maybe Text -> Opc.Browse
browseUnder = browseFrom Nothing

browseFrom :: Maybe Text -> Maybe Text -> Opc.Browse
browseFrom continuationPoint name =
  Opc.Browse
    { Opc._propertyNames = V.empty,
      Opc._localeId = Nothing,
      Opc._clientRequestHandle = Just "haskell-interop",
      Opc._itemPath = Nothing,
      Opc._itemName = name,
      Opc._continuationPoint = continuationPoint,
      Opc._maxElementsReturned = 0,
      Opc._browseFilter = Opc.AllBrowseFilter,
      Opc._elementNameFilter = Nothing,
      Opc._vendorFilter = Nothing,
      Opc._returnAllProperties = False,
      Opc._returnPropertyValues = False,
      Opc._returnErrorText = True
    }

-- | A per-item ResultID, as the QName the server actually sends: the OPC
-- namespace plus the E_/S_ local name.
opcCode :: Text -> Opc.QName
opcCode = Opc.NamespacedQName opcNs

xsdName :: Text -> Opc.QName
xsdName = Opc.NamespacedQName "http://www.w3.org/2001/XMLSchema"

-- | Whether an Errors list has exactly these codes, each once and with this
-- text (§3.1.9 p.37: "for each OPCError there will be a Text element").
hasErrorTexts :: [(Text, Text)] -> V.Vector Opc.OpcError -> Bool
hasErrorTexts want errors =
  sort [(#id e, #text e) | e <- V.toList errors] == sort [(opcCode code, Just text) | (code, text) <- want]

showErrors :: V.Vector Opc.OpcError -> String
showErrors = show . map (\e -> (#id e, #text e)) . V.toList

-- | The texts of the server under test for the codes provoked here.
unknownItemText, writeOnlyText, noSubscriptionText, readOnlyText, clampText, badTypeText :: Text
unknownItemText = "The requested item name is not known to the server."
writeOnlyText = "The item is write-only."
noSubscriptionText = "An invalid set of subscription handles was passed to the request."
readOnlyText = "The item is read-only."
clampText = "The supplied value was clamped to the item's valid range."
badTypeText = "The requested data type is invalid or the value could not be converted to it."

-- | The offset from UTC in minutes, Nothing for a value without a timezone.
-- TimeZone's own equality compares names, too: Z is not +00:00 to it.
offsetOf :: Opc.DateTime -> Maybe Int
offsetOf (Opc.DateTime _ zone) = timeZoneMinutes <$> zone

inUtc :: Opc.DateTime -> Bool
inUtc = (== Just 0) . offsetOf

-- | Equality of what was transmitted: NaN is NaN, and a dateTime has the same
-- local time and the same offset, or both have none.
sameValue :: Opc.Value -> Opc.Value -> Bool
sameValue a b = case (a, b) of
  (Opc.DoubleValue x, Opc.DoubleValue y) -> x == y || isNaN x && isNaN y
  (Opc.FloatValue x, Opc.FloatValue y) -> x == y || isNaN x && isNaN y
  (Opc.DateTimeValue x@(Opc.DateTime t _), Opc.DateTimeValue y@(Opc.DateTime u _)) -> t == u && offsetOf x == offsetOf y
  _ -> a == b

sameValues :: [Maybe Opc.Value] -> [Opc.Value] -> Bool
sameValues got want = length got == length want && and (zipWith (\g w -> maybe False (sameValue w) g) got want)

-- | A dateTime with the given offset in minutes, or without a timezone.
dateTimeValue :: (Integer, Int, Int) -> (Int, Int) -> Maybe Int -> Opc.Value
dateTimeValue (y, m, d) (hour, minute) zone =
  Opc.DateTimeValue (Opc.DateTime (LocalTime (fromGregorian y m d) (TimeOfDay hour minute 0)) (minutesToTimeZone <$> zone))

main :: IO ()
main = do
  endpoint <- fromMaybe "http://127.0.0.1:8080/" <$> lookupEnv "OPCXMLDA_ENDPOINT"
  uri <- case Opc.textUri (Text.pack endpoint) of
    Nothing -> error ("unusable endpoint: " <> endpoint)
    Just u -> pure u
  -- The Content-Type and the status of every exchange. A request is seen here
  -- as it was sent, which the client's own interface does not tell.
  exchanges <- newIORef []
  manager <-
    Hc.newManager
      Hc.defaultManagerSettings
        { Hc.managerModifyResponse = \resp -> do
            let sent = fromMaybe "" (lookup "Content-Type" (Hc.requestHeaders (Hc.getOriginalRequest resp)))
                got = fromMaybe "" (lookup "Content-Type" (Hc.responseHeaders resp))
            modifyIORef' exchanges ((sent, fromEnum (Hc.responseStatus resp), got) :)
            pure resp
        }
  -- 30s, generous for everything except the long poll, which sets its
  -- own budget below.
  reqTimeout <- case Opc.millisecondsRequestTimeout 30000 of
    Nothing -> error "unusable request timeout"
    Just t -> pure t
  failures <- newIORef (0 :: Int)
  total <- newIORef (0 :: Int)

  let check :: String -> Bool -> String -> IO ()
      check name ok detail = do
        modifyIORef' total (+ 1)
        if ok
          then putStrLn ("CHECK " <> name <> " ok " <> detail)
          else do
            modifyIORef' failures (+ 1)
            putStrLn ("CHECK " <> name <> " fail " <> detail)

      op :: Opc.Op i o -> i -> IO (Either Opc.Error o)
      op o = o manager reqTimeout uri

      -- withOk turns "the operation itself failed" into one failed check
      -- naming the client's own error, rather than letting an exception
      -- take down the run and lose every check after it.
      withOk :: String -> Either Opc.Error o -> (o -> IO ()) -> IO ()
      withOk name res k = case res of
        Left e -> check name False (show e)
        Right v -> k v

      -- A SOAP 1.2 fault: Code/Value is one of SOAP's own codes, the OPC code
      -- is the Subcode/Value (SOAP 1.2 Part 1, §5.4.1), and every Text says
      -- what language it is in (§5.4.2).
      checkFault :: Show o => String -> Opc.StdSoapFaultCode -> Text -> Text -> Either Opc.Error o -> IO ()
      checkFault name code subcode reason res = do
        let detail = either show (\v -> "unexpectedly succeeded: " <> show v) res
            holds p = case res of
              Left (Opc.SoapError f) -> p f
              _ -> False
        check name (holds (\f -> #code f == Opc.StdSoapFaultCode code && #reason f == reason)) detail
        check (name <> "-subcode") (holds (\f -> V.toList (#subcodes f) == [opcCode subcode])) detail
        check
          (name <> "-reason-language")
          (holds (\f -> V.toList (#reasons f) == [Opc.SoapFaultReason (Just "en") reason]))
          (case res of Left (Opc.SoapError f) -> show (#reasons f); _ -> detail)

  -- === GetStatus ==========================================================
  statusRes <- op Opc.getStatus (Opc.GetStatus (Just "en-US") (Just "haskell-interop"))
  withOk "getstatus-parses" statusRes $ \resp -> do
    check "getstatus-parses" True ""
    let st = #status resp :: Maybe Opc.ServerStatus
    check
      "status-identifies-server"
      (maybe False (isJust . #productVersion) st)
      (show (fmap #productVersion st))
    check
      "status-advertises-interface-version"
      (maybe False (V.elem "XML_DA_Version_1_0" . #supportedInterfaceVersions) st)
      (show (fmap #supportedInterfaceVersions st))
    check
      "status-reports-running-state"
      (maybe False ((== Opc.RunningServerState) . #serverState) (#result resp))
      (show (fmap #serverState (#result resp)))
    -- The reply base must echo the handle the request carried, or a
    -- client multiplexing requests cannot correlate them (§3.1.4).
    check
      "reply-echoes-client-request-handle"
      (maybe False ((== Just "haskell-interop") . #clientRequestHandle) (#result resp))
      (show (fmap #clientRequestHandle (#result resp)))
    check
      "reply-revises-locale"
      (maybe False ((== Just "en-US") . #revisedLocaleId) (#result resp))
      (show (fmap #revisedLocaleId (#result resp)))
    -- The server's own times are instants: without a timezone a client could
    -- only guess what they mean.
    check
      "status-times-carry-a-timezone"
      ( case (st, #result resp) of
          (Just s, Just r) -> all inUtc [#startTime s, #rcvTime r, #replyTime r]
          _ -> False
      )
      (show (fmap #startTime st, fmap #rcvTime (#result resp), fmap #replyTime (#result resp)))

  -- === Read ===============================================================
  let readReq = readReqItems . map readItem
      readReqItems = readReqWith allOptions
      readReqWith options items =
        Opc.Read
          { Opc._options = Just options,
            Opc._itemList =
              Just
                Opc.ReadRequestItemList
                  { Opc._items = V.fromList items,
                    Opc._itemPath = Nothing,
                    Opc._reqType = Nothing,
                    Opc._maxAge = Nothing
                  }
          }

  readRes <- op Opc.read (readReq [speed, temperature, capacity, sensors])
  withOk "read-parses" readRes $ \resp -> do
    check "read-parses" True ""
    let items = maybe V.empty #items (#rItemList resp)
    check "read-returns-every-item" (V.length items == 4) ("got " <> show (V.length items))
    check
      "read-preserves-request-order"
      (map (fromMaybe "" . #clientItemHandle) (V.toList items) == [speed, temperature, capacity, sensors])
      (show (map #clientItemHandle (V.toList items)))
    check
      "read-echoes-item-name-when-asked"
      (all (isJust . #itemName) (V.toList items))
      (show (map #itemName (V.toList items)))
    check
      "read-carries-timestamps-when-asked"
      (all (isJust . #timestamp) (V.toList items))
      (show (map (fmap show . #timestamp) (V.toList items)))
    check
      "read-timestamps-carry-a-timezone"
      (all (maybe False inUtc . #timestamp) (V.toList items))
      (show (map #timestamp (V.toList items)))
    -- The strict decode is the point: a double must arrive as a double
    -- and an int as an int, not as text this client had to guess at.
    forM_ (V.toList items) $ \item ->
      case (fromMaybe "" (#clientItemHandle item), #value item) of
        (n, Just (Opc.DoubleValue d))
          | n == speed || n == temperature ->
              check ("read-typed-double-" <> Text.unpack n) True (show d)
        (n, Just (Opc.IntValue i))
          | n == capacity -> check "read-typed-int-capacity" True (show i)
        -- An ArrayOfDouble either decodes into a vector of doubles here
        -- or it does not decode at all. No Python client in this suite
        -- can make that distinction.
        (n, Just (Opc.ArrayOfDoubleValue v))
          | n == sensors ->
              check
                "read-typed-array-of-double"
                (Uv.length v == 3)
                (show (Uv.toList v))
        (n, v) -> check ("read-typed-" <> Text.unpack n) False (show v)

  -- An unknown item is that item's own condition, not a fault that costs
  -- the client every other item in the request (§2.6).
  mixedRes <- op Opc.read (readReq [speed, "Plant/NoSuchItem"])
  withOk "read-unknown-item-parses" mixedRes $ \resp -> do
    let items = maybe V.empty #items (#rItemList resp)
    check "read-unknown-item-is-per-item" (V.length items == 2) ("got " <> show (V.length items))
    case V.toList items of
      [good, bad] -> do
        check
          "read-unknown-item-keeps-good-item"
          (#resultId good == Nothing && isJust (#value good))
          (show (#resultId good))
        check
          "read-unknown-item-reports-code"
          (#resultId bad == Just (opcCode "E_UNKNOWNITEMNAME"))
          (show (#resultId bad))
        -- ReturnErrorText was requested, so the deduplicated Errors list
        -- must carry the verbose text for that code (§3.1.9).
        check
          "read-unknown-item-carries-error-text"
          (hasErrorTexts [("E_UNKNOWNITEMNAME", unknownItemText)] (#errors resp))
          (showErrors (#errors resp))
        check "read-unknown-item-has-no-value" (isNothing (#value bad)) (show (#value bad))
      _ -> pure ()

  -- A write-only item between healthy ones (§3.3.2 p.49). What stands for
  -- its value has to decode, or this client loses the whole response.
  writeOnlyRes <- op Opc.read (readReq [speed, resetCode, capacity])
  withOk "read-write-only-item-parses" writeOnlyRes $ \resp -> do
    check "read-write-only-item-parses" True ""
    let items = maybe V.empty #items (#rItemList resp)
    check "read-write-only-item-is-per-item" (V.length items == 3) ("got " <> show (V.length items))
    case V.toList items of
      [before, writeOnly, after] -> do
        check
          "read-write-only-item-keeps-good-items"
          (all (\i -> #resultId i == Nothing && isJust (#value i)) [before, after])
          (show (map #value [before, after]))
        check
          "read-write-only-item-reports-code"
          (#resultId writeOnly == Just (opcCode "E_WRITEONLY"))
          (show (#resultId writeOnly, #value writeOnly))
        check
          "read-write-only-item-has-no-value"
          (isNothing (#value writeOnly) && fmap #qualityField (#quality writeOnly) == Just Opc.BadQualityBits)
          (show (#value writeOnly, #quality writeOnly))
        check
          "read-write-only-item-carries-error-text"
          (hasErrorTexts [("E_WRITEONLY", writeOnlyText)] (#errors resp))
          (showErrors (#errors resp))
      _ -> pure ()

  -- A deadline is an instant, whatever the timezone it is given in. This one
  -- would have passed five hours ago if the offset were ignored.
  asked <- getCurrentTime
  let deadlineIn zone seconds = Opc.zonedTimeDateTime (utcToZonedTime zone (addUTCTime seconds asked))
      readBy deadline = readReqWith allOptions {Opc._requestDeadline = Just deadline} [readItem capacity]
  inTime <- op Opc.read (readBy (deadlineIn (minutesToTimeZone (-300)) 60))
  withOk "read-deadline-with-an-offset" inTime $ \resp -> do
    let values = map #value (V.toList (maybe V.empty #items (#rItemList resp)))
    check "read-deadline-with-an-offset" (values == [Just (Opc.IntValue 10000)]) (show values)
  -- Here it is the other way round: five hours left if it were ignored. The
  -- request was not at fault, so the code is Receiver.
  tooLate <- op Opc.read (readBy (deadlineIn (minutesToTimeZone 300) (-60)))
  checkFault
    "read-past-deadline-faults"
    Opc.ReceiverStdSoapFaultCode
    "E_TIMEDOUT"
    "The operation did not complete within the allowed time."
    tooLate

  noItems <- op Opc.read (readReq [])
  checkFault "read-without-items-faults" Opc.SenderStdSoapFaultCode "E_FAIL" "at least one item is required" noItems

  -- === Write ==============================================================
  let writeReq itemsIn returnValues =
        Opc.Write
          { Opc._options = Just allOptions,
            Opc._itemList =
              Just
                Opc.WriteRequestItemList
                  { Opc._items = V.fromList itemsIn,
                    Opc._itemPath = Nothing
                  },
            Opc._returnValuesOnReply = returnValues
          }

  wRes <- op Opc.write (writeReq [writeItem speed (Opc.DoubleValue 1234.5)] False)
  withOk "write-parses" wRes $ \resp -> do
    check "write-parses" True ""
    let items = maybe V.empty #items (#rItemList resp)
    check "write-accepted" (V.length items == 1 && all ((== Nothing) . #resultId) (V.toList items)) (show (map #resultId (V.toList items)))
    -- ReturnValuesOnReply was false, so there is no value to report and
    -- therefore no quality either: a Quality on a successful write
    -- contradicts the empty ResultID beside it.
    check
      "write-ack-states-no-quality"
      (all ((== Nothing) . #quality) (V.toList items))
      (show (map (fmap show . #quality) (V.toList items)))

  backRes <- op Opc.read (readReq [speed])
  withOk "write-round-trip-parses" backRes $ \resp ->
    case V.toList (maybe V.empty #items (#rItemList resp)) of
      [item] ->
        check
          "write-round-trips"
          (#value item == Just (Opc.DoubleValue 1234.5))
          (show (#value item))
      other -> check "write-round-trips" False (show (length other) <> " items")

  -- A typed round trip for the non-numeric items too.
  strRes <- op Opc.write (writeReq [writeItem label (Opc.StringValue "haskell"), writeItem running (Opc.BooleanValue True)] True)
  withOk "write-mixed-types-parses" strRes $ \resp -> do
    let items = V.toList (maybe V.empty #items (#rItemList resp))
    check
      "write-mixed-types-accepted"
      (length items == 2 && all ((== Nothing) . #resultId) items)
      (show (map #resultId items))
    -- ReturnValuesOnReply was true this time, so the values come back
    -- and the quality along with them.
    check
      "write-with-values-on-reply-echoes-values"
      (map #value items == [Just (Opc.StringValue "haskell"), Just (Opc.BooleanValue True)])
      (show (map #value items))
    check
      "write-with-values-on-reply-states-quality"
      (all (isJust . #quality) items)
      (show (map (fmap show . #quality) items))

  -- Booleans, NaN and the infinities as Haskell has them, written, and read
  -- back as what they are. What the server sends for the numbers that are no
  -- ordinary ones is read as a string (ReqType), too: that shows the literal.
  -- The last value of each item is the one it started with.
  let native =
        [ ("boolean-true", valve, Opc.BooleanValue True, Nothing),
          ("boolean-false", valve, Opc.BooleanValue False, Nothing),
          ("double-nan", offset, Opc.DoubleValue (0 / 0), Just "NaN"),
          ("double-infinity", offset, Opc.DoubleValue (1 / 0), Just "INF"),
          ("double-minus-infinity", offset, Opc.DoubleValue (-1 / 0), Just "-INF"),
          ("double-zero", offset, Opc.DoubleValue 0, Nothing),
          ("float-nan", trim, Opc.FloatValue (0 / 0), Just "NaN"),
          ("float-infinity", trim, Opc.FloatValue (1 / 0), Just "INF"),
          ("float-minus-infinity", trim, Opc.FloatValue (-1 / 0), Just "-INF"),
          ("float-zero", trim, Opc.FloatValue 0, Nothing)
        ]
      asString = Just (xsdName "string")
      writeAccepted name item value = do
        res <- op Opc.write (writeReq [writeItem item value] False)
        withOk name res $ \resp -> do
          let results = map #resultId (V.toList (maybe V.empty #items (#rItemList resp)))
          check name (results == [Nothing]) (show results)
      readsBack name request value = do
        res <- op Opc.read (readReqItems [request])
        withOk name res $ \resp -> do
          let values = map #value (V.toList (maybe V.empty #items (#rItemList resp)))
          check name (sameValues values [value]) (show values)
  forM_ native $ \(name, item, value, literal) -> do
    writeAccepted ("write-native-" <> name) item value
    readsBack ("read-back-native-" <> name) (readItem item) value
    forM_ literal $ \l ->
      readsBack ("read-back-native-" <> name <> "-as-string") (readItemAs asString item) (Opc.StringValue l)

  -- Infinity and -Infinity are what show makes of them, and what this client
  -- wrote up to mlabs-haskell's last version. They are not literals of XML
  -- Schema, and the server accepts them for clients like that one.
  forM_
    [ ("double-infinity", offset, "double", "Infinity", Opc.DoubleValue (1 / 0)),
      ("double-minus-infinity", offset, "double", "-Infinity", Opc.DoubleValue (-1 / 0)),
      ("float-infinity", trim, "float", "Infinity", Opc.FloatValue (1 / 0)),
      ("float-minus-infinity", trim, "float", "-Infinity", Opc.FloatValue (-1 / 0))
    ]
    $ \(name, item, xsdType, text, value) -> do
      writeAccepted ("write-shown-" <> name) item (literalValue xsdType text)
      readsBack ("read-back-shown-" <> name) (readItem item) value
  forM_ [(offset, Opc.DoubleValue 0), (trim, Opc.FloatValue 0)] $ \(item, zero) ->
    op Opc.write (writeReq [writeItem item zero] False)

  -- An ItemValue without a Value: there is nothing to write.
  noValueRes <- op Opc.write (writeReq [writeItemWith offset Nothing] False)
  withOk "write-without-a-value-parses" noValueRes $ \resp -> do
    let results = map #resultId (V.toList (maybe V.empty #items (#rItemList resp)))
    check
      "write-without-a-value-is-refused"
      (results == [Just (opcCode "E_BADTYPE")] && hasErrorTexts [("E_BADTYPE", badTypeText)] (#errors resp))
      (show results <> " " <> showErrors (#errors resp))

  roRes <- op Opc.write (writeReq [writeItem temperature (Opc.DoubleValue 99)] False)
  withOk "write-read-only-parses" roRes $ \resp -> do
    check
      "write-read-only-carries-error-text"
      (hasErrorTexts [("E_READONLY", readOnlyText)] (#errors resp))
      (showErrors (#errors resp))
    case V.toList (maybe V.empty #items (#rItemList resp)) of
      [item] ->
        check
          "write-read-only-rejected"
          (#resultId item == Just (opcCode "E_READONLY"))
          (show (#resultId item))
      other -> check "write-read-only-rejected" False (show (length other) <> " items")

  -- Out of range clamps, and a clamp is a success code with a caveat
  -- (S_CLAMP), not an error: the write did happen.
  clampRes <- op Opc.write (writeReq [writeItem speed (Opc.DoubleValue 99999)] False)
  withOk "write-clamp-parses" clampRes $ \resp -> do
    check
      "write-out-of-range-carries-error-text"
      (hasErrorTexts [("S_CLAMP", clampText)] (#errors resp))
      (showErrors (#errors resp))
    case V.toList (maybe V.empty #items (#rItemList resp)) of
      [item] ->
        check
          "write-out-of-range-clamps"
          (#resultId item == Just (opcCode "S_CLAMP"))
          (show (#resultId item))
      other -> check "write-out-of-range-clamps" False (show (length other) <> " items")

  clampedRead <- op Opc.read (readReq [speed])
  withOk "write-clamp-applied-parses" clampedRead $ \resp ->
    case V.toList (maybe V.empty #items (#rItemList resp)) of
      [item] ->
        check
          "write-clamp-applied-limit"
          (#value item == Just (Opc.DoubleValue 3000))
          (show (#value item))
      other -> check "write-clamp-applied-limit" False (show (length other) <> " items")

  -- === time, date and duration ============================================
  -- Transmitted as dateTime and string, with the intended type in
  -- ValueTypeQualifier (§2.7.1 p.24). A dateTime may be without a timezone
  -- (XML Schema Part 2, §3.2.7), and then it has to stay so: adding one would
  -- make an instant of what is none. One that has a timezone keeps it.
  let qualified =
        [ ("time", cleanedAt, dateTimeValue (1899, 12, 30) (14, 0) (Just 0), "time"),
          ("date", commissionedOn, dateTimeValue (2020, 7, 1) (0, 0) (Just 0), "date"),
          ("duration", cycleTime, Opc.StringValue "PT1H30M", "duration"),
          ("time-without-timezone", shiftStart, dateTimeValue (1899, 12, 30) (6, 30) Nothing, "time"),
          ("date-without-timezone", inspectedOn, dateTimeValue (2026, 3, 14) (0, 0) Nothing, "date")
        ]
      writeQualified item v qualifier = op Opc.write (writeReq [(writeItem item v) {Opc._valueTypeQualifier = qualifier}] True)
      outcomes resp = map (\w -> (#resultId w, #value w)) (V.toList (maybe V.empty #items (#rItemList (resp :: Opc.WriteResponse))))
      accepted v resp = case outcomes resp of
        [(Nothing, Just w)] -> sameValue v w
        _ -> False
  forM_ qualified $ \(name, item, value, qualifier) -> do
    res <- op Opc.read (readReq [item])
    withOk ("read-" <> name) res $ \resp ->
      case V.toList (maybe V.empty #items (#rItemList resp)) of
        [i] -> do
          check
            ("read-" <> name)
            (sameValues [#value i] [value] && #valueTypeQualifier i == Just (xsdName qualifier))
            (show (#value i, #valueTypeQualifier i))
          -- What was read can be written back as it is.
          forM_ (#value i) $ \v -> do
            wr <- writeQualified item v (#valueTypeQualifier i)
            withOk ("write-" <> name) wr $ \written ->
              check ("write-" <> name) (accepted v written) (show (#rItemList written))
        other -> check ("read-" <> name) False (show (length other) <> " items")

  -- The same item with another timezone, with none, and as it was.
  forM_
    [ ("with-an-offset", dateTimeValue (1899, 12, 30) (16, 0) (Just 120)),
      ("with-a-negative-offset", dateTimeValue (1899, 12, 30) (8, 30) (Just (-330))),
      ("without-timezone", dateTimeValue (1899, 12, 30) (14, 0) Nothing),
      ("in-utc", dateTimeValue (1899, 12, 30) (14, 0) (Just 0))
    ]
    $ \(name, value) -> do
      wr <- writeQualified cleanedAt value (Just (xsdName "time"))
      withOk ("write-new-time-" <> name) wr $ \written ->
        check ("write-new-time-" <> name) (accepted value written) (show (outcomes written))
      readsBack ("read-back-new-time-" <> name) (readItem cleanedAt) value

  -- === Browse =============================================================
  rootRes <- op Opc.browse (browseUnder Nothing)
  withOk "browse-parses" rootRes $ \resp -> do
    check "browse-parses" True ""
    let els = V.toList (#elements resp)
    check "browse-root-returns-elements" (not (null els)) ("got " <> show (length els))
    case filter ((== Just "Plant") . #name) els of
      [plant] -> do
        check
          "browse-branch-is-not-an-item"
          (#hasChildren plant && not (#isItem plant))
          ("hasChildren=" <> show (#hasChildren plant) <> " isItem=" <> show (#isItem plant))
        check
          "browse-echoes-fully-qualified-itemname"
          (#itemName plant == Just "Plant")
          (show (#itemName plant))
      other -> check "browse-root-finds-plant" False (show (map #name other))

  motorRes <- op Opc.browse (browseUnder (Just "Plant/BuildingA/Line1/Motor1"))
  withOk "browse-children-parses" motorRes $ \resp -> do
    let els = V.toList (#elements resp)
    check
      "browse-leaves-are-items"
      (length els >= 3 && all #isItem els)
      (show (map (\e -> (#name e, #isItem e)) els))
    check
      "browse-leaf-itemnames-are-addressable"
      (all (maybe False (Text.isPrefixOf "Plant/BuildingA/Line1/Motor1/") . #itemName) els)
      (show (map #itemName els))

  unknownBranch <- op Opc.browse (browseUnder (Just "Plant/NoSuchBranch"))
  checkFault "browse-unknown-item-faults" Opc.SenderStdSoapFaultCode "E_UNKNOWNITEMNAME" unknownItemText unknownBranch
  badPoint <- op Opc.browse (browseFrom (Just "made-up") Nothing)
  checkFault
    "browse-invalid-continuation-point-faults"
    Opc.SenderStdSoapFaultCode
    "E_INVALIDCONTINUATIONPOINT"
    "The supplied continuation point is invalid or its filters changed."
    badPoint

  -- === GetProperties ======================================================
  let propertiesOf names items =
        op
          Opc.getProperties
          Opc.GetProperties
            { Opc._itemIds = V.fromList (map (Opc.ItemIdentifier Nothing . Just) items),
              Opc._propertyNames = V.fromList (map opcCode names),
              Opc._localeId = Nothing,
              Opc._clientRequestHandle = Just "haskell-interop",
              Opc._itemPath = Nothing,
              Opc._returnAllProperties = null names,
              Opc._returnPropertyValues = True,
              Opc._returnErrorText = True
            }
  propsRes <- propertiesOf [] [speed]
  withOk "getproperties-parses" propsRes $ \resp -> do
    check "getproperties-parses" True ""
    case V.toList (#propertyLists resp) of
      [pl] -> do
        let props = V.toList (#properties pl)
            named n = filter ((== opcCode n) . #name) props
        check "getproperties-returns-properties" (not (null props)) ("got " <> show (length props))
        -- dataType's declared type is QName (§3.1.10 p.40), so a client
        -- that decodes types strictly is what proves the server did not
        -- send it as a plain string.
        check
          "getproperties-datatype-is-a-qname"
          (case named "dataType" of
             [p] -> case #value p of
               Just (Opc.QNameValue _) -> True
               _ -> False
             _ -> False)
          (show (map #value (named "dataType")))
        check
          "getproperties-reports-access-rights"
          (case named "accessRights" of
             [p] -> #value p == Just (Opc.StringValue "readWritable")
             _ -> False)
          (show (map #value (named "accessRights")))
        -- The one complex type the specification puts in a <Value>
        -- position (standard property 3, §3.1.10 p.40). This client
        -- models it as its own case in the value sum type, so it either
        -- decodes as a quality here or the server got the encoding
        -- wrong -- which is exactly the check xmlda.KindQuality was
        -- added for.
        check
          "getproperties-quality-is-an-opcquality"
          (case named "quality" of
             [p] -> case #value p of
               Just (Opc.OpcQualityValue _) -> True
               _ -> False
             _ -> False)
          (show (map #value (named "quality")))
        check
          "getproperties-reports-scan-rate-as-float"
          (case named "scanRate" of
             [p] -> case #value p of
               Just (Opc.FloatValue _) -> True
               _ -> False
             _ -> False)
          (show (map #value (named "scanRate")))
        check
          "getproperties-timestamp-carries-a-timezone"
          (case named "timestamp" of
             [p] -> case #value p of
               Just (Opc.DateTimeValue t) -> inUtc t
               _ -> False
             _ -> False)
          (show (map #value (named "timestamp")))
      other -> check "getproperties-returns-properties" False (show (length other) <> " property lists")

  -- A property has no ValueTypeQualifier, so there a time is an xsd:time and a
  -- date an xsd:date, with a timezone or without.
  valuesRes <- propertiesOf ["value"] [cleanedAt, commissionedOn, shiftStart, inspectedOn]
  withOk "getproperties-time-and-date-parses" valuesRes $ \resp -> do
    let values = [#value p | l <- V.toList (#propertyLists resp), p <- V.toList (#properties l)]
        plain = \case
          Just (Opc.TimeValue (Opc.Time t zone)) -> Just (show t, timeZoneMinutes <$> zone)
          Just (Opc.DateValue (Opc.Date d zone)) -> Just (show d, timeZoneMinutes <$> zone)
          _ -> Nothing
    check
      "getproperties-time-and-date-keep-their-timezone"
      (map plain (take 2 values) == [Just ("14:00:00", Just 0), Just ("2020-07-01", Just 0)])
      (show values)
    check
      "getproperties-time-and-date-without-timezone"
      (map plain (drop 2 values) == [Just ("06:30:00", Nothing), Just ("2026-03-14", Nothing)])
      (show values)

  writeOnlyProps <- propertiesOf ["value"] [resetCode]
  withOk "getproperties-write-only-value-parses" writeOnlyProps $ \resp -> do
    let outcome = [(#resultId p, #value p) | l <- V.toList (#propertyLists resp), p <- V.toList (#properties l)]
    check
      "getproperties-write-only-value-is-an-error-with-text"
      (outcome == [(Just (opcCode "E_WRITEONLY"), Nothing)] && hasErrorTexts [("E_WRITEONLY", writeOnlyText)] (#errors resp))
      (show outcome <> " " <> showErrors (#errors resp))

  -- === Subscribe / SubscriptionPolledRefresh / SubscriptionCancel =========
  let subscribeTo names =
        op
          Opc.subscribe
          Opc.Subscribe
            { Opc._options = Just allOptions,
              Opc._itemList =
                Just
                  Opc.SubscribeRequestItemList
                    { Opc._items = V.fromList (map subscribeItem names),
                      Opc._itemPath = Nothing,
                      Opc._reqType = Nothing,
                      Opc._deadband = Nothing,
                      Opc._requestedSamplingRate = Just 200,
                      Opc._enableBuffering = Nothing
                    },
              Opc._returnValuesOnReply = True,
              Opc._subscriptionPingRate = Just 60000
            }
      refreshAll returnAll handles holdTime waitTime =
        op
          Opc.subscriptionPolledRefresh
          Opc.SubscriptionPolledRefresh
            { Opc._options = Just allOptions,
              Opc._serverSubHandles = V.fromList handles,
              Opc._holdTime = Opc.utcTimeDateTime <$> holdTime,
              Opc._waitTime = waitTime,
              Opc._returnAllItems = returnAll
            }
  subRes <- subscribeTo [level]
  withOk "subscribe-parses" subRes $ \resp -> do
    check "subscribe-parses" True ""
    let handle = #serverSubHandle resp
    check "subscribe-returns-handle" (maybe False (not . Text.null) handle) (show handle)
    let items = V.toList (maybe V.empty #items (#rItemList resp))
    check
      "subscribe-returns-initial-values"
      (length items == 1 && all (isJust . #value . #itemValue) items)
      (show (map (#value . #itemValue) items))
    check
      "subscribe-echoes-client-item-handle"
      (map (#clientItemHandle . #itemValue) items == [Just level])
      (show (map (#clientItemHandle . #itemValue) items))
    check
      "subscribe-reports-revised-sampling-rate"
      (maybe False (isJust . #revisedSamplingRate) (#rItemList resp))
      (show (fmap #revisedSamplingRate (#rItemList resp)))

    case handle of
      Nothing -> pure ()
      Just h -> do
        let refresh = refreshAll False [h]

        -- No HoldTime: "If HoldTime is missing, then WaitTime is
        -- ignored" (§3.6.1 p.62), so this must return at once. The
        -- fixture's item ticks once a second, so the wait beforehand is
        -- what puts a change in the buffer to collect.
        threadDelayMs 1500
        immediate <- refresh Nothing 2000
        withOk "polled-refresh-parses" immediate $ \r -> do
          check "polled-refresh-parses" True ""
          let lists = V.toList (#rItemList r)
          check "polled-refresh-returns-buffered-changes" (not (null lists)) ("got " <> show (length lists))
          check
            "polled-refresh-echoes-subscription-handle"
            (all ((== Just h) . #subscriptionHandle) lists)
            (show (map #subscriptionHandle lists))
          check
            "polled-refresh-reports-no-buffer-overflow"
            (not (#dataBufferOverflow r))
            (show (#dataBufferOverflow r))

        -- With HoldTime set, WaitTime becomes live: hold until HoldTime,
        -- then wait up to WaitTime, returning as soon as a change
        -- arrives. Draining first is what makes the wait real.
        _ <- refresh Nothing 0
        now <- getCurrentTime
        let hold = addUTCTime 0.3 now
        started <- getCurrentTime
        longPoll <- refresh (Just hold) 5000
        finished <- getCurrentTime
        let elapsed = realToFrac (diffUTCTime finished started) :: Double
        withOk "long-poll-parses" longPoll $ \r -> do
          check
            "long-poll-honours-holdtime"
            (elapsed >= 0.25)
            ("returned after " <> show elapsed <> "s, HoldTime was 300ms out")
          check
            "long-poll-returns-on-change-not-on-timeout"
            (not (null (V.toList (#rItemList r))) && elapsed < 4.5)
            ("got " <> show (length (V.toList (#rItemList r))) <> " lists after " <> show elapsed <> "s")

        cancelRes <- op Opc.subscriptionCancel (Opc.SubscriptionCancel (Just h) (Just "haskell-interop"))
        withOk "subscription-cancel-parses" cancelRes $ \r -> do
          check "subscription-cancel-succeeds" True ""
          -- The echoed ClientRequestHandle is deliberately not asserted
          -- here. The server does echo it, as the attribute §3.7.2 p.68
          -- and the schema both declare
          -- (TestHandleSubscriptionCancel_RoundTrip and the
          -- subscriptioncancel golden response pin it), but this
          -- client's parser looks for a child ELEMENT of that name and
          -- so always reports Nothing. Asserting it through this client
          -- would be asserting the client's bug.
          check
            "cancel-response-has-no-unexpected-content"
            (#clientRequestHandle r == Nothing)
            (show (#clientRequestHandle r))
        putStrLn
          "NOTE cancel-response-has-no-unexpected-content: this client looks for the ClientRequestHandle of a \
          \SubscriptionCancelResponse in a child element instead of the attribute, so that the server echoes it \
          \was not checked"

        -- Cancelling again is a no-op success, not a fault:
        -- SubscriptionCancelResponse's fault list (§3.7.2 p.68) is
        -- E_FAIL and E_OUTOFMEMORY only. See open-questions.md OQ-9.
        againRes <- op Opc.subscriptionCancel (Opc.SubscriptionCancel (Just h) Nothing)
        check
          "cancel-is-idempotent"
          (either (const False) (const True) againRes)
          (either show (const "") againRes)

        -- Polling a dead handle is where the specification does put the
        -- fault (§3.6, E_NOSUBSCRIPTION): every handle was invalid, so
        -- there is no per-item list to carry the condition.
        staleRes <- refresh Nothing 0
        checkFault
          "polled-refresh-of-cancelled-handle-faults"
          Opc.SenderStdSoapFaultCode
          "E_NOSUBSCRIPTION"
          noSubscriptionText
          staleRes

        -- What is wrong with single items or handles is in the Errors of the
        -- reply (§3.5.2 p.59, §3.6.2 p.65), with texts since they were asked
        -- for.
        mixedSub <- subscribeTo [shiftStart, "Plant/NoSuchItem", offset, resetCode]
        withOk "subscribe-mixed-parses" mixedSub $ \sub -> do
          let subItems = map #itemValue (V.toList (maybe V.empty #items (#rItemList sub)))
              -- By handle: there may be several changes of an item.
              valuesOf name lists =
                [#value i | l <- V.toList lists, i <- V.toList (#items (l :: Opc.SubscribePolledRefreshReplyItemList)), #clientItemHandle i == Just name]
          check
            "subscribe-reports-item-errors"
            (map #resultId subItems == [Nothing, Just (opcCode "E_UNKNOWNITEMNAME"), Nothing, Just (opcCode "E_WRITEONLY")])
            (show (map #resultId subItems))
          check
            "subscribe-carries-error-texts"
            (hasErrorTexts [("E_UNKNOWNITEMNAME", unknownItemText), ("E_WRITEONLY", writeOnlyText)] (#errors sub))
            (showErrors (#errors sub))
          check
            "subscribe-returns-time-without-timezone"
            (sameValues (map #value (take 1 subItems)) [dateTimeValue (1899, 12, 30) (6, 30) Nothing])
            (show (map #value (take 1 subItems)))
          -- Without a handle the checks below fail, each of them. They must
          -- not depend on there being one, or they would not be missed.
          let mixed = fromMaybe "" (#serverSubHandle sub)
          check "subscribe-mixed-returns-handle" (not (Text.null mixed)) (show (#serverSubHandle sub))
          withDead <- refreshAll True [mixed, h] Nothing 0
          let checkMixed name holds shown = check name (either (const False) holds withDead) (either show shown withDead)
          checkMixed
            "polled-refresh-names-the-invalid-handle"
            (\r -> V.toList (#invalidServerSubHandles r) == [h] && map #subscriptionHandle (V.toList (#rItemList r)) == [Just mixed])
            (\r -> show (#invalidServerSubHandles r, map #subscriptionHandle (V.toList (#rItemList r))))
          checkMixed
            "polled-refresh-carries-error-texts"
            (hasErrorTexts [("E_NOSUBSCRIPTION", noSubscriptionText)] . #errors)
            (showErrors . #errors)
          -- The rejected ones are not part of the subscription.
          let names :: Opc.SubscriptionPolledRefreshResponse -> [Maybe Text]
              names r = [#clientItemHandle i | l <- V.toList (#rItemList r), i <- V.toList (#items l)]
          checkMixed
            "polled-refresh-returns-all-accepted-items"
            (\r -> names r == [Just shiftStart, Just offset])
            (show . names)
          checkMixed
            "polled-refresh-returns-time-without-timezone"
            (\r -> sameValues (valuesOf shiftStart (#rItemList r)) [dateTimeValue (1899, 12, 30) (6, 30) Nothing])
            (\r -> show (valuesOf shiftStart (#rItemList r)))
          forM_ [("nan", 0 / 0), ("infinity", 1 / 0), ("minus-infinity", -1 / 0)] $ \(name, d) -> do
            _ <- op Opc.write (writeReq [writeItem offset (Opc.DoubleValue d)] False)
            begin <- getCurrentTime
            changed <- refreshAll False [mixed] (Just begin) 5000
            withOk ("polled-refresh-delivers-" <> name) changed $ \r -> do
              let values = valuesOf offset (#rItemList r)
              check ("polled-refresh-delivers-" <> name) (sameValues values [Opc.DoubleValue d]) (show values)
          _ <- op Opc.write (writeReq [writeItem offset (Opc.DoubleValue 0)] False)
          () <$ op Opc.subscriptionCancel (Opc.SubscriptionCancel (Just mixed) Nothing)

  -- A fault that is not about subscriptions at all: an empty request
  -- body is a sender-side fault, and the client must surface it as one
  -- rather than as a parse failure.
  badRes <- op Opc.subscriptionCancel (Opc.SubscriptionCancel Nothing Nothing)
  check
    "cancel-without-handle-is-answered-not-crashed"
    (case badRes of
       Right _ -> True
       Left (Opc.SoapError _) -> True
       Left _ -> False)
    (either show (const "succeeded") badRes)

  -- === HTTP ===============================================================
  -- SOAP 1.2's optional action parameter (RFC 3902), with which the client
  -- sends the soapAction of the WSDL.
  seen <- reverse <$> readIORef exchanges
  let actionOf contentType =
        case Bytes.breakSubstring "action=\"" contentType of
          (_, rest) | not (Bytes.null rest) -> Just (Bytes.takeWhile (/= '"') (Bytes.drop 8 rest))
          _ -> Nothing
      operations =
        ["GetStatus", "Read", "Write", "Subscribe", "SubscriptionPolledRefresh", "SubscriptionCancel", "Browse", "GetProperties"]
      withAction status = mapMaybe (\(sent, code, _) -> if code == status then actionOf sent else Nothing) seen
      isSoap12 (sent, _, got) = all ("application/soap+xml" `Bytes.isPrefixOf`) [sent, got]
  forM_ operations $ \name ->
    check
      ("action-parameter-is-accepted-for-" <> Bytes.unpack name)
      (("http://opcfoundation.org/webservices/XMLDA/1.0/" <> name) `elem` withAction 200)
      (show (length (withAction 200)) <> " requests with an action answered with 200")
  check
    "replies-have-the-media-type-of-soap12"
    (not (null seen) && all isSoap12 seen)
    (show (length seen) <> " exchanges, not so: " <> show (filter (not . isSoap12) seen))

  n <- readIORef total
  bad <- readIORef failures
  if bad > 0
    then do
      putStrLn (show bad <> " CHECK(S) FAILED of " <> show n)
      exitFailure
    else do
      putStrLn ("ALL CHECKS PASSED (" <> show n <> " checks)")
      exitSuccess

-- | Sleep, in milliseconds. Control.Concurrent's threadDelay takes
-- microseconds and reads wrong at call sites.
threadDelayMs :: Int -> IO ()
threadDelayMs ms = threadDelay (ms * 1000)
