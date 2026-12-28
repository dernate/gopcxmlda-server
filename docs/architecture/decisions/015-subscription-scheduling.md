# ADR-015: One timer per polled subscription, and budgets for calls that do not return

## Status
Accepted. Supersedes ADR-008.

Date: 2026-12-28

## Context
ADR-008 chose a timer per subscription and one semaphore around the backend call. A context deadline does not
stop a call. With a backend that ignores its context, or a device that stops answering, the semaphore's slots
stay taken and every subscription stops; and a read of many items does not say which of them hangs.

## Decision
- A polled subscription has one timer (`clock.Clock.AfterFunc`), armed for the next item that is due. Each
  item keeps its own grid of due times. Nothing runs while nothing is due.
- Every backend call of the engine runs on its own goroutine, which the engine stops waiting for after a time
  limit. For polls and `WatchItems` that is `PollTimeout`, or a shorter `BackendTimeout`; `Subscribe`'s reads
  and rate revision are bounded by `BackendTimeout` and the request's context; a range question by 2 s at
  most.
- `MaxConcurrentPolls` bounds polls that are running. Hard limits bound the calls that are inside the backend,
  given-up ones included, separately for polls, one subscription, `Subscribe`'s reads, the optional calls and
  the range questions.
- The items of a read that hung are taken out of the normal polls and tested until those that answer are
  told apart from those that hang, which are retried with a back-off.
- A subscription with a `ChangeNotifier` has one goroutine that receives its events.

[subscription-model.md](../subscription-model.md) has the limits and rules.

## Alternatives considered
- **One goroutine and ticker per subscription**: rejected, one permanent goroutine each.
- **Only the semaphore** (ADR-008): rejected, one hung device stops everything.
- **No limit on given-up calls**: rejected, the process grows without bound.

## Consequences
- Healthy subscriptions keep their rates while a device hangs, within the limits.
- Healthy items that share a read with a hung one report `E_TIMEDOUT` until they are told apart.
- A backend that ignores its context can use up the budgets for good.
- Calls of `Read`, `Write`, `Browse` and `GetProperties` requests are not covered by these limits.
