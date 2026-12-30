# Architecture

`gopcxmlda-server` is a Go library for OPC XML-DA 1.0 servers. An application implements the `backend`
interfaces for its data source; the library does the HTTP, SOAP and protocol work and keeps the
subscriptions. It has no dependencies beyond the standard library.

The [decision records](decisions/README.md) say why it has this shape.

## Layers

```
 HTTP                      server.Server (optional), or the application's own net/http server
        │
 Request handling          server.Handler: origin and host checks, limits, deadlines, server state
        │
 SOAP envelope             internal/soap: Envelope[T], Fault
        │
 Messages                  internal/wire: dispatch, the requests and responses of the 8 operations,
        │                  reading and writing values and qualities
        │
 Operations                server: one file per operation; turns messages into backend calls and back
        │
 Subscription engine       internal/subscription: polling and push, buffering, refresh, expiry
        │
 Backend contract          backend: StatusProvider, Reader, Writer, Browser, PropertyReader,
        │                  optional ChangeNotifier and SamplingRateReviser
        │
 Data source               the application
```

The vocabulary that all layers share, `xmlda` (values, qualities, result codes, names), knows nothing of XML.
`clock` and `telemetry` are the time source and the logging and metrics interfaces that `server.Deps` takes.
[package-structure.md](package-structure.md) has the packages and who may import whom;
[data-flow.md](data-flow.md) follows a request and a subscribed value through these layers.

## Composition

`server.New(Deps, Config)` validates the backend (`Backend.Validate`: `Status` and `Reader` are required) and
the configuration (contradictory or impossible settings are refused, all of them named in one error), fills
the defaults and creates the subscription engine. The result is an `http.Handler`.

`server.NewServer` wraps the handler in a `net/http.Server` with the connection timeouts of the
configuration. It speaks HTTP/1.1 only and serves once.

## Lifecycle

- `Handler.BeginShutdown` cancels every subscription and refuses new ones. Waiting refresh calls return.
- `Handler.Shutdown(ctx)` does the same and then waits, as long as `ctx` allows, for the background work of
  the subscriptions.
- `Server.Shutdown(ctx)` calls `BeginShutdown`, then `http.Server.Shutdown` (and closes the connections if
  `ctx` ends first), then waits for the background work. The order matters: a long poll that still waits
  would otherwise hold up the HTTP server.

## Concurrency

- What one request needs belongs to that request. Shared between requests are the subscription engine, a
  cache of the server status (`Config.StatusCacheTTL`), the request slots, the memory budget and the
  rate-limited logging.
- Backend calls run on goroutines of their own, so that the server can stop waiting for one that does not
  return. A backend can therefore be called concurrently, and a call that was given up can still be running
  when the next one starts. `Config.MaxConcurrentBackendCalls` puts one bound on the calls inside the backend,
  given-up ones included (`internal/backendslots`).
- A polled subscription has no goroutine while nothing is due; a pushed one has one that receives its
  events. See [subscription-model.md](subscription-model.md).
- Time goes through `clock.Clock` in the subscription engine's scheduling and waiting. Connection deadlines,
  the bound on a backend call of a request and a few internal waits use real time
  ([ADR-009](decisions/009-clock-abstraction.md)).

## Errors

There are two channels, and what a backend returns picks one:

- An `error` from the call that an operation consists of (`GetStatus`, `Read`, `Write`, `Browse`,
  `GetProperties`, and the first read of `Subscribe`) is a failure of the whole operation and becomes a SOAP
  fault. A call that only supports an operation degrades instead: if `ReviseSamplingRates` fails, the
  requested rates stand; if `WatchItems` fails, the subscription is polled; if the question for a range fails,
  the deadband is ignored; a failed poll read gives its items a result code; after a failed read-back the
  reply of `Write` has no values, and the items' diagnostic texts say why.
- A `ResultID` in a `backend.Result` (or in a `ChangeEvent`) belongs to one item. It becomes the item's
  `ResultID` and an entry in the reply's `Errors` list.

See [error-mapping.md](../specification/error-mapping.md),
[ADR-013](decisions/013-backend-error-mapping.md) and [ADR-016](decisions/016-fault-http-status.md).

## Extension points

- `backend.Backend`: everything but `Status` and `Reader` is optional.
- `server.Config`: limits, timeouts, `ReadOnly`, `RequiresFault`, `ErrorText`, `AllowedOrigins`,
  `AllowedHosts`.
- `server.Server.Middleware` and `TLSConfig`, or the application's own HTTP server around the handler.
- `clock.Clock`, `telemetry.Logger`, `telemetry.Metrics`.

The library has no authentication of its own. It belongs in a middleware or a proxy in front of the handler.
The values that a middleware puts into the request context reach the backend, also in the calls for a
subscription that the request created.

## Security boundaries

- Before a body is read: origin and host checks (`Config.AllowedOrigins`, `Config.AllowedHosts`), the method,
  a slot among `Config.MaxConcurrentRequests`, and the media type.
- While it is read and decoded: size (`MaxRequestBodyBytes`), memory of all requests together
  (`MaxBufferedBytes`), nesting depth, items per list, length of namespace names.
- After decoding: length of identifiers, items per subscription, and the limits of the subscription engine.
- Replies are bounded by `MaxResponseBytes`.
- `Config.ReadOnly`, or a backend without a `Writer`, answers the written items with `E_ACCESS_DENIED`
  without calling the backend; a malformed item keeps its own code.
- A subscription handle is a bearer secret: 16 random bytes, and whoever has it can poll and cancel the
  subscription. Logs have its first 8 characters only.
- Request and reply bodies are not logged. Log messages about single items name the item.

See also [server-configuration.md](../server-configuration.md) and [limitations.md](../limitations.md).
