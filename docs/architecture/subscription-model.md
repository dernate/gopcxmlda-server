# Subscription Model

The subscription engine is `internal/subscription`. It implements `Subscribe`, `SubscriptionPolledRefresh`
and `SubscriptionCancel`. It knows the backend contract and `xmlda`, not HTTP or XML. Its settings are fields
of `server.Config` ([server-configuration.md](../server-configuration.md)); the values given here are their
defaults.

Each rule names the test that pins it, or says that no test does. Test files are in `internal/subscription`,
or in `server` for names marked with †. The defaults of the fields of `server.Config` given here are pinned by
`TestConfig_Defaults` †.

| File | Role |
|---|---|
| `manager.go` | `Manager`, its settings, storage, budgets, shutdown |
| `create.go` | `Subscribe`: initial read, sampling rates, deadbands; cancel |
| `poll.go` | Scheduling of polls, change detection, buffering |
| `push.go` | `ChangeNotifier`: watch, events, fallback to polling |
| `order.go` | The order of pushed values: late events, what is dropped, the outcome of reads of watched items |
| `calls.go` | Every backend call of the engine: timeouts, panics, limits |
| `suspects.go` | Items whose read hung |
| `refresh.go` | `SubscriptionPolledRefresh`: waiting, taking the changes, delivery |
| `reduce.go` | A refresh that does not fit into a reply |
| `reaper.go` | Expiry of abandoned subscriptions |

## Creating a subscription

| Rule | Test |
|---|---|
| The items are read once. An item with an `E_` code is not subscribed; one with an `S_` code is. If none is left, there is no handle. | `TestCreate_PartiallyValid_SubscriptionCreated`, `TestCreate_AllInvalidItems_EmptyHandle`, `TestCreate_SuccessCodeItemIsStillSubscribed` |
| A handle is 16 bytes from `crypto/rand`, in hex. It is a bearer secret: whoever has it can poll and cancel. Logs have 8 characters of it. | `TestHandle_Is128BitsOfCryptoRand`, `TestLog_HasNoWholeHandle` (logs) |
| `MaxConcurrentSubscriptions` (10000) and `MaxTotalSubscribedItems` (200000) are checked at the moment of insertion. | `TestCreate_MaxConcurrentSubscriptions_ConcurrentRace`, `TestCreate_TotalItemBudget`, `TestTotalItems_TracksTheMap` |
| The subscription keeps the context values of the `Subscribe` request, not its cancellation or deadline. All later backend calls have them. | `TestCreate_SubscriptionCarriesRequestContextValues`, `TestCreate_RequestCancellationDoesNotKillTheSubscription` |
| A `SubscriptionPingRate` of 0 becomes `DefaultSubscriptionPingRate` (60 s); `MaxSubscriptionPingRate` (24 h) caps it. | `TestCreate_PingRateZero_ResolvesToDefault`, `TestReaper_LongestPingRate` |
| If the reply does not reach the client, the subscription is cancelled. | `TestSubscribe_UndeliveredReplyLeavesNoSubscription` † |

### Sampling rates

| Rule | Test |
|---|---|
| A requested rate of 0 means the fastest: `MinSamplingRate` (100 ms), or the rate a `SamplingRateReviser` names if that is slower. With a negative `MinSamplingRate` and no answer from a reviser it is `DefaultSamplingRate`. | `TestHandleSubscribe_MinSamplingRate` † |
| An item without a requested rate gets `DefaultSamplingRate` (1 s). | `TestHandleSubscribe_SamplingRateZeroIsTheFastest` †; the 1 s: `TestHandleSubscribe_MinSamplingRate` † |
| No item is sampled faster than `MinSamplingRate`. A negative value switches this floor off. | `TestHandleSubscribe_MinSamplingRate` † |
| The backend may revise rates (`SamplingRateReviser`). | `TestCreate_BackendRevisesSamplingRate` |
| If that fails or returns the wrong number of rates, the requested ones stand. | `TestCreate_RateRevisionFailureHonorsRequest` |
| A client that named a rate above 0 and gets another one is told with `S_UNSUPPORTEDRATE`, which replaces a success code of the backend's in that reply. | `TestSubscribe_RevisedRateIsToldWhateverTheCode` † |
| A rate of 0 asks for no particular rate, so there is no `S_UNSUPPORTEDRATE`. | `TestHandleSubscribe_SamplingRateZeroIsTheFastest` † |

### Deadbands

The deadband is a percentage of the range from the properties `lowEU` to `highEU`, asked for once at
`Subscribe`, for the items that have a deadband.

| Rule | Test |
|---|---|
| Without a range, or without a `PropertyReader`, every change is reported. | `TestDeadband_IsMeasuredAgainstTheRange` |
| The question waits at most 2 s, and at most a quarter of the time the request has left. A question that gets no answer, or is refused by a limit, costs only the deadband. | `TestDeadband_RangeQueryIsShort`, `TestDeadband_StuckRangeQueryCostsOnlyTheDeadband` |

## Polling

Each polled subscription has at most one armed timer for its polls, however many items and sampling rates it
has (the reaper adds one for the whole server), and no goroutine while nothing is due
(`TestPoll_OneTimerAndNoGoroutineWhileNothingIsDue`).

| Rule | Test |
|---|---|
| Each item keeps its own grid of due times, at its own rate. A late tick does not shift the grid. | `TestPoll_EveryItemKeepsItsOwnRate`, `TestSchedulePoll_DoesNotDriftWithSlowBackend` |
| An item that is a whole period behind drops the missed samples. | `TestTakeIfDue_DropsMissedSlots` |
| An item due within a tenth of its period is read together with those that are due. | `TestPoll_ManyRatesAreReadTogether` |
| The timer is armed again before reading, so a slow read delays only its own items. | `TestStuck_OthersKeepTheirRate` (other subscriptions), `TestStuck_BoundedPerSubscription` (another item of the same one) |
| A failed read, a panic, or a wrong number of results gives every item of the read an error code. It is reported once while it lasts. | `TestHandlePolledRefresh_FailedPollIsReported` †, `TestPoll_PanickingReadIsReported`, `TestWrongResultCount_FailsEveryItem` † |

### Change detection

A change is a different result code, quality or value (`poll.go`).

- A numeric value with a deadband has to move by at least the band, measured from the last value **reported**
  (`TestApplyUpdate_DeadbandReferenceIsLastReportedValue`). A numeric array is reported if any element does
  (`TestSampleChanged_DeadbandAppliesToArrays`).
- A change to or from NaN counts; NaN after NaN does not (`TestSampleChanged_NaNTransition`).
- A value that is not sent because of its quality does not count (`TestSampleChanged_HiddenValue`).
- An `E_` code is reported without a value; an `S_` code goes with the value
  (`TestApplyUpdate_ErrorCodeStillSuppressesSample`, `TestApplyUpdate_SuccessCodeKeepsDeliveringValues`).

## Push

If the `Reader` is a `ChangeNotifier`, the engine calls `WatchItems` and receives the events on one goroutine
per subscription (`TestPush_OneGoroutineForEachSubscription`).

| Rule | Test |
|---|---|
| If `WatchItems` fails or does not return in time, or the channel closes early, the subscription is polled. | `TestPush_FallsBackToPollOnWatchItemsError`, `TestPush_WatchItemsTimeout_FallsBackToPoll`, `TestPush_UncleanChannelClose_FallsBackToPoll` |
| The items are read after the watch is set up, so that a change between `Subscribe`'s read and the watch is not lost. The read is repeated until the item has been read or has had an event in order. | `TestPush_ChangeBeforeTheWatchIsNotLost`, `TestPush_ReadAfterTheWatchIsRepeated`, `TestPush_ReadIsRepeatedAfterAnyFailure` |
| An event's `Err` or `E_` `ResultID` becomes the item's result code; a later good event ends it. | `TestPush_ChangeEventError_ReportedThenRecovers` (`Err`), `TestHandlePolledRefresh_CodesOfPushedChanges` † (`ResultID`) |
| An item subscribed twice gets every event twice, once per client handle. | `TestPush_DuplicateItemRef_BothClientHandlesUpdated` |

Events are not thinned to the sampling rate ([limitations](../limitations.md#pushed-values-are-not-thinned)).

### The order of pushed values

The server delivers the values of an item in the order of their timestamps (§2.5.4, p.18), whatever order the
backend reports them in. A client gets an earlier timestamp after a later one in two cases. A refresh with
`ReturnAllItems` gives an unchanged value of a watched item the present time, and a change that arrives later
can carry an earlier one. And a read of the server's own can show that an item's time has gone back: that
value is delivered with its older timestamp, and the order starts again from there. A read of a polled item is
always delivered as read; an older read of a watched item only if it follows a late event and is not older
than that event.

Per item the engine keeps the newest time known (`Subscribe`'s read, a later read or an event), the **floor**,
which is the time of the newest value taken for a reply or else of `Subscribe`'s read, and the time of the
last late event. A **late** event is one older than the newest time known; one without a timestamp counts as
the latest known of the item and is never late.

| Rule | Test |
|---|---|
| A late event that is not older than the floor is put in its place among the changes not yet collected, behind those of the same time. Without `EnableBuffering` it is left out if a newer change waits. | `TestPush_Order`, `TestPush_OrderModel` |
| A late event older than the floor is dropped, without `DataBufferOverflow`, and logged, bounded like other entries about single items. The floor holds also if the reply it was taken for is lost, and for `Subscribe`'s value also if no reply carried it. | `TestPush_EventsArePutInOrderOfTime`, `TestPush_Order`, `TestPush_DroppedEventIsLogged` |
| After a late event the engine reads that item, one sampling period of the item later. An event of it that is not late, before the read, takes it back. | `TestPush_ReadingAfterLateEvents`, `TestPush_DroppedEventIsVerified`, `TestPush_ReadWaitsTheItemsOwnPeriod` |
| While such reads are followed by late events again, the next comes no sooner than 2, 4, 8 … sampling periods after the last, at most one minute or one period if that is longer. Only an event in order ends this. | `TestPush_ReadingAfterLateEvents`, `TestPush_OrderModel`, `TestPush_ReadWaitsTheItemsOwnPeriod` |
| A read older than the newest time known is ignored, unless a late event had come when it began and the read is not older than that event: then the item's newest time and floor go back to that of the read. | `TestPush_ReadingAfterLateEvents`, `TestPush_Order`, `TestItem_IgnoredReadKeepsTheLaterLateEvent` |
| A late event that arrives while a read is under way is left for a later read. | `TestPush_LateEventDuringARead` |
| The reads of watched items are made like polls, by the poll engine: one that fails is repeated no sooner than the sampling rate allows, one that hangs is read by itself (below); an item that never answers is read no more often than a polled one. | `TestPush_FailedVerificationIsRepeated`, `TestPush_ItemThatCannotBeRead`, `TestPush_VerificationWithoutASlot` |
| A subscription that was never watched keeps its poll timer to its polls. | `TestPush_PolledSubscriptionKeepsItsTimer` |

What this costs and what a backend owes for it is in
[limitations](../limitations.md#pushed-values-are-put-in-order-of-time-at-a-price).

## Slow and hung backends

A context deadline asks a call to stop; it does not stop it. Every call of the engine therefore runs on its own
goroutine, which the engine stops waiting for; the call's context is done then. T below is `PollTimeout` (30 s), or `BackendTimeout` if that is
shorter.

| Rule | Test |
|---|---|
| A poll read is waited for at most T. | `TestStuck_BoundedPerSubscription`; the default of 30 s: `TestConfig_Defaults` † |
| `WatchItems` is waited for at most T. | `TestPush_WatchItemsTimeout_FallsBackToPoll` |
| `Subscribe`'s read and `ReviseSamplingRates` are bounded by `BackendTimeout` (by default 5 s more than `RequestTimeout`) and by the request's context, not by T. | `TestCreate_StuckReads`, `TestCreate_WhatBoundsItsCalls` |
| Only if neither of those sets a limit, `PollTimeout` bounds them. | `TestCreate_WhatBoundsItsCalls` |
| A range question is waited for at most 2 s (above). | `TestDeadband_RangeQueryIsShort` |
| A call that was given up is counted until it returns. | `TestShutdown_WaitsForAbandonedCall`, `TestCreate_StuckReads` |

| Limit | Value | Test |
|---|---|---|
| Polls at once, reads of watched items included (`MaxConcurrentPolls`) | 32; up to three times as many while reads are stuck | `TestSlots_BoundTheReadsInTime` |
| Polls inside the backend, all subscriptions, stuck ones included | 128 × `MaxConcurrentPolls`, at least 4096 | `TestGates_Limits` |
| Calls inside the backend for one subscription's polls | 24 | `TestGates_Limits` |
| `Subscribe`'s reads | 1024 | `TestGates_Limits` |
| `ReviseSamplingRates` and `WatchItems` | 1024 | `TestGates_Limits` |
| Range questions (`GetProperties`) | 128 | `TestGates_Limits` |

What happens to a call that a limit refuses depends on the call:

| Rule | Test |
|---|---|
| A poll read that is refused, or that waits 3 T for a free poll slot, gives its items `E_TIMEDOUT`. | `TestStuck_GlobalLimit`, `TestPoll_WithoutASlotIsReported` |
| A refused read of `Subscribe` fails the `Subscribe` with an `E_TIMEDOUT` fault. | `TestCreate_StuckReads` |
| A refused `ReviseSamplingRates` leaves the requested rates. | `TestCreate_RefusedRateRevisionAndWatch` |
| A refused `WatchItems` leaves the subscription polled. | `TestCreate_RefusedRateRevisionAndWatch`; the log entry: `TestLog_HasNoWholeHandle` |
| A refused range question leaves the item without deadband. | `TestDeadband_StuckRangeQueryCostsOnlyTheDeadband` |

**Back-off.** A read of several items that hangs does not say which item is to blame. All of them become
suspects: they report `E_TIMEDOUT` and are left out of the normal polls, and are then tested, singly if a call
is stuck.

| Rule | Test |
|---|---|
| An item that answers returns to normal sampling. | `TestSuspects_HealthyItemsAreCleared` |
| An item that hangs on its own is dead. If its calls return, it is retried at its sampling rate. | `TestSuspects_BackendThatHonoursItsContext`, `TestSuspects_RetriesKeepTheSamplingRate` |
| When a stuck call returns after all, its items are tested without waiting. | `TestSuspects_ReturnOfAStuckCallEndsTheWait`, `TestStuck_RecoversWithinOnePeriod` |
| If its calls stay stuck, it is retried after T, 2T, 4T and so on, so that the next retry is about as far away as the outage has lasted. | `TestSuspects_RetryIntervalsAndTotals`, `TestSuspects_RetriesDuringAnOutage` |
| Those retries are limited, because each may stay stuck. The limits matter only for a backend whose calls never return: one that honours its context has its dead items retried at their sampling rate, for ever. | `TestSuspects_BackendThatHonoursItsContext`, `TestSuspects_RetriesDuringAnOutage` |
| Four cases, for one subscription's first outage while the server-wide limit of calls is not used up; the last retry is made this many call timeouts after the first read that hung: 1 dead item of 1, 131089; 1 of 1000, 32785; all of 1000, 65553; 10 of 1000, 144. | `TestSuspects_RetryIntervalsAndTotals` |
| Up to 11 dead items are told apart from the healthy ones before the subscription's limit of calls is reached. With more, the healthy items that had no turn yet stay `E_TIMEDOUT`. | `TestSuspects_HealthyItemsAreCleared` |
| With more than 10 dead items among healthy ones, the dead ones are retried for no longer than the search. After the retries, only the return of a call helps. | no test pins this beyond the cases above |
| A size of a group read that hung is tried again only after a wait, which doubles each time. | `TestSuspects_BackOffOfASizeThatHangs` |

The comment at the top of `suspects.go` lists what this does and does not guarantee, with measured times. The
points that matter in operation (no test pins them as such):

- While the items are being sorted out, healthy items of the same subscription report `E_TIMEDOUT`.
- Items on unreliable devices belong in subscriptions of their own.
- A backend has to honour its context. The limits on retries above are for one that does not.
- `Config.MaxConcurrentBackendCalls` bounds all calls of a `Handler` together, those of requests included; a
  device that takes one request at a time needs 1 ([server
  configuration](../server-configuration.md#one-bound-for-all-backend-calls)). Without it, there is no such
  bound. A call keeps its slot until the method returns.
- For a backend that ignores its context, the budgets above are used up over the life of a subscription or of
  the process, and items can then stay `E_TIMEDOUT` until a call returns.

## Buffering and overflow

| Rule | Test |
|---|---|
| Without `EnableBuffering`, only the latest change is kept. | `TestPolledRefresh_NoBuffering_KeepsOnlyLatest` |
| With it, changes are kept up to `MaxBufferedSamplesPerItem` (100); the oldest are purged first, the latest is never. | `TestPolledRefresh_Buffering_CapturesMultipleChanges`, `TestPolledRefresh_BufferOverflow_SetsDataBufferOverflow` |
| Buffered samples of all items together are bounded by `MaxTotalBufferedSamples` (1000000). Beyond it, an item keeps its latest change only; other items keep their older ones ([limitations](../limitations.md#a-full-shared-buffer-does-not-discard-the-oldest-values)). | `TestSampleBudget_ExhaustionDegradesToLatestValue` |
| A loss sets `DataBufferOverflow` in the reply, and `S_DATAQUEUEOVERFLOW` on the item's oldest entry that is not an error. It replaces a success code of the backend's; an error code stays. | `TestHandlePolledRefresh_OverflowMarksTheAffectedItem` †, `TestPolledRefresh_LossIsMarkedWhateverTheCode` †, `TestSnapshot_OverflowMarkSparesErrors` |

A success code of the backend's that was replaced by the server's is delivered again when the value or the code
changes, or with `ReturnAllItems` (`TestSubscribe_RevisedRateIsToldWhateverTheCode` †,
`TestPolledRefresh_LossIsMarkedWhateverTheCode` †).

## The refresh

| Rule | Test |
|---|---|
| Without `HoldTime`, the call returns at once. | `TestPolledRefresh_NoHoldTime_ReturnsImmediately` |
| Without `HoldTime`, `WaitTime` is ignored. | `TestPolledRefresh_WaitTimeWithoutHoldTime_IsIgnored`, `TestPolledRefresh_WaitTimeWithoutHoldTime` † |
| With it, the call holds until then, whatever changes, and then waits up to `WaitTime` for a change. | `TestPolledRefresh_HoldTime_NoChanges_WaitsFullDuration`, `TestPolledRefresh_EarlyReturnOnChangeDuringWait`, `TestPolledRefresh_ChangeDuringHold_ReturnsFastAfterHoldElapses` |
| `HoldTime` plus `WaitTime` are bounded by `MaxPolledRefreshWait` (120 s). A later `HoldTime` is shortened, or refused with `E_INVALIDHOLDTIME` with `StrictHoldTime`. | `TestHandlePolledRefresh_HoldTimeBeyondMaxWait_ClampsByDefault` †, `TestHandlePolledRefresh_HoldTimeBeyondMaxWait_StrictRejects` † |
| A handle that another refresh is using gives `E_BUSY`. A handle named twice in one request is taken once. | `TestPolledRefresh_OverlappingCalls_EBusy`, `TestPolledRefresh_DisjointHandles_NoFalseBusy`, `TestPolledRefresh_DuplicateHandleInOneRequest_NoSelfBusy` |
| Unknown handles are listed in `InvalidServerSubHandles`. If none is valid, the fault is `E_NOSUBSCRIPTION`. | `TestPolledRefresh_InvalidHandleMixedWithValid`, `TestPolledRefresh_AllInvalidHandles_ErrNoSubscription` |
| Cancelling a subscription does not end a wait that has others; cancelling the last one does. So does shutdown. | `TestPolledRefresh_CancelOneOfSeveral`, `TestPolledRefresh_CancelMidHold_UnblocksImmediately`, `TestPolledRefresh_ShutdownMidHold_UnblocksImmediately` |

### `ReturnAllItems`

The reply has every item with its current value, and with `EnableBuffering` the recorded changes before it.
`WaitTime` is ignored. A polled item has the timestamp of its latest sample; a pushed item that did not change
has the present time (`TestPolledRefresh_ReturnAllItems_IgnoresWaitTime`,
`TestPolledRefresh_ReturnAllItemsIsCurrent`, `TestPolledRefresh_SpecTimestampTable`,
`TestPolledRefresh_ReturnAllItems_ErrorReportedOnce`).

### First values

With `ReturnValuesOnReply` false, the client does not have the values, so each item **owes** its value: the
first refresh reports it, and does not wait for a change (`TestHandlePolledRefresh_FirstOneHasTheInitialValues` †, `TestPolledRefresh_OwedValueEndsTheWait`). The same holds for a value that the `SubscribeResponse`
left out because of the reply's size (`TestSubscribe_ValuesNotLookedAtComeWithARefresh` †). Owed
values that do not fit into one reply come in several
(`TestHandlePolledRefresh_InitialValuesInSeveralReplies` †).

### Delivery

The changes of a refresh stay with the subscription until the reply is delivered. If it is not, the next
refresh reports them again, with what came after (`TestPolledRefreshFunc_PutsBackWhatIsNotDelivered`,
`TestPolledRefresh_UndeliveredChangesAreNotLost` †). Only an answered refresh, one answered with a
fault included, counts as a sign of life (`TestPolledRefreshFunc_OnlyAnAnswerKeepsTheSubscription`).

### A reply that does not fit

The oldest changes are left out until the reply fits into `MaxResponseBytes` (`reduce.go`). The memory budget
(`MaxBufferedBytes`) reduces a reply only if the reply would not fit even with the server idle
(`TestMemoryBudget_RefreshIsReducedToIt` †). A budget that is busy with other requests gives an
`E_OUTOFMEMORY` fault, and the changes stay (`TestMemoryBudget_RefusedRefreshLosesNothing` †).

- The room is shared equally among the subscriptions, and among the items of each
  (`TestReduce_SharesTheRoom`).
- An item for whose latest change there is no room waits for the next refresh. That is no overflow.
- **Fairness.** What waits goes first, the longest first. One of n items gets an entry in one of the next n
  delivered replies, whatever the others do (`TestReduce_WaitingItemsTakeTurns`,
  `TestHandlePolledRefresh_InitialValuesAreNotStarved` †).
- **A value that no reply has room for** is purged if the item has a newer entry. If it has none, the item
  gets `E_OUTOFMEMORY` once instead of the value, the others get theirs, and the item goes on with its next
  change (`TestReduce_TooLargeIsToldOnce`, `TestPolledRefresh_OversizeValue` †). `E_OUTOFMEMORY` is
  the specification's example of an item code that lets the operation as a whole succeed (§2.6, p.21).
- With `ReturnAllItems` every item is listed; one without room for its value has `E_OUTOFMEMORY`, and the
  value comes with a later refresh if a reply can hold it at all
  (`TestPolledRefresh_ReturnAllItemsWithoutRoomForAll` †).

## Cancel, expiry and shutdown

| Rule | Test |
|---|---|
| Cancelling an unknown or cancelled handle does nothing, and the reply is the usual one. | `TestCancel_Idempotent` |
| A subscription that no refresh has used for `SubscriptionPingRate` × `ReapGraceMultiplier` (2) is removed. The check runs every `ReapInterval` (10 s). | `TestReaper_AbandonsSubscriptionPastGracePeriod`, `TestReaper_OnlyAbandonedSubscriptionsAreReaped` |
| A subscription with a refresh in progress is not removed. | `TestReaper_DoesNotReapDuringPolledRefresh` |
| `BeginShutdown` cancels all subscriptions and refuses new ones; `Wait` waits for the engine's goroutines. | `TestCreate_AfterBeginShutdown_ErrShuttingDown`, `TestShutdown_NoGoroutineLeak_MixedPollAndPush`, `TestManagerWait_BlocksForInFlightPollCallback` |

## Storage

The subscriptions are a map under a `sync.RWMutex`; each has its own mutex, and so has each item
([ADR-007](decisions/007-subscription-storage.md)). Scheduling is described in
[ADR-015](decisions/015-subscription-scheduling.md).
