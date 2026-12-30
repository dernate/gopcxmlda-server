# Server configuration

`server.NewServer(addr, deps, cfg)` returns a `server.Server` with its own `net/http` server.
`server.New(deps, cfg)` returns only the `server.Handler`, an `http.Handler` to mount in a server of your
own.

## Dependencies

| `server.Deps` field | Meaning |
| --- | --- |
| `Backend` | the data source, see [implementing a backend](backend-implementation.md); `Status` and `Reader` are required |
| `Clock` | nil: the real clock. For tests there is `clock/clocktest` |
| `Logger` | nil: **nothing is logged** |
| `Metrics` | nil: no metrics |

## Config

`server.Config{}` is a usable configuration: a field left at zero has its default. The specification sets no
numeric limits; all of them are this library's. The column "Negative" of the tables says what a negative
value does: "off" switches the limit off, "refused" means that `New` and `NewServer` return an error.
`Config.WithDefaults()` returns the effective values. A test
([`server/defaults_test.go`](../server/defaults_test.go)) pins the defaults of these tables.

### Sizes of requests and replies

| Field | Default | Negative | What it bounds |
| --- | --- | --- | --- |
| `MaxItemsPerRequest` | 1000 | off | Items of one `Read`, `Write`, `Subscribe` or `GetProperties`, handles of a refresh, property names of a `Browse` or `GetProperties`, and items times names of a `GetProperties` |
| `MaxRequestBodyBytes` | 4 MiB | refused | The request body, and the document decoded from it. Larger: fault `E_OUTOFMEMORY` |
| `MaxIdentifierLength` | 1024 bytes | off | Each string of a client that is kept, passed to the backend or repeated in the reply: item path and name, handles, locale, `ReqType`, property and type names, namespace URIs. It protects against small requests with huge replies. Too long for one item: that item fails; for the request: fault. Values, continuation points and the `Browse` filters are bounded only by the body size |
| `MaxElementDepth` | 64 | off | Nesting of elements in a request, checked before decoding, because deep nesting is expensive to decode |
| `MaxResponseBytes` | 32 MiB | off, only if `MaxBufferedBytes` is negative too | The encoded reply. Larger: fault `E_OUTOFMEMORY`, except as described below |
| `MaxBufferedBytes` | 256 MiB, or more if one request at both limits above takes more | off | Memory of all requests in flight for their bodies and replies. The first 128 KiB of each request are not counted. A value too small for one request is refused. Used up: fault `E_OUTOFMEMORY` |
| `MaxBrowseElements` | 5000 | off | Elements of one `Browse` reply; more are reported with `MoreElements`. Smaller pages for a request naming more than 17 properties |

A `Write` whose results would not fit is refused before anything is written; if only the values to be
returned do not fit, it is carried out and answered without them, and its items then have quality `bad`
([limitations](limitations.md#e_outofmemory-also-for-one-item-and-for-overload)). A refresh that is too large leaves out the
oldest changes and sets `DataBufferOverflow`; what still does not fit comes with the next refresh, and a
single value larger than a reply is replaced by `E_OUTOFMEMORY` for its item, once.

`MaxBufferedBytes` does not count the backend's own values, subscriptions or connection buffers. With the
default `GOGC=100` the Go heap grows to about twice what is in use; `GOMEMLIMIT` sets a soft limit for it. A client that reads slowly holds its
reply for long (see `ResponseWriteTimeout`); where clients are not trusted to read swiftly, lower
`MaxResponseBytes`.

### Concurrency

| Field | Default | Negative | What it bounds |
| --- | --- | --- | --- |
| `MaxConcurrentRequests` | 1024 | off | Requests in flight. The next one is refused with a fault `E_OUTOFMEMORY`, not queued |
| `MaxConcurrentPolledRefresh` | 3/4 of `MaxConcurrentRequests` | no separate limit | `SubscriptionPolledRefresh` calls in flight, so that long polls leave room for other operations. Has to be below `MaxConcurrentRequests` |
| `MaxConcurrentPolls` | 32 | refused | Reads for polled subscriptions and of watched items that run at once, see [device load](#device-load) |
| `MaxConcurrentBackendCalls` | no bound (`WithDefaults` gives -1) | no bound | Calls inside the backend of one `Handler`, of all methods together, see [one bound for all backend calls](#one-bound-for-all-backend-calls) |

Size `MaxConcurrentRequests` for the waiting long polls you expect; other requests occupy a slot only
briefly. These limits do not limit what a client may open: against one that keeps opening connections, limit
per client in front of the server.

### Subscriptions

| Field | Default | Negative | What it bounds |
| --- | --- | --- | --- |
| `MaxConcurrentSubscriptions` | 10000 | off | Subscriptions |
| `MaxItemsPerSubscription` | 1000, or `MaxTotalSubscribedItems` if less | off | Items of one subscription; not more than the total |
| `MaxTotalSubscribedItems` | 200000 | off | Items of all subscriptions |
| `MaxBufferedSamplesPerItem` | 100 | refused | Buffered changes of one item; the oldest are dropped, and `DataBufferOverflow` says so |
| `MaxTotalBufferedSamples` | 1000000 | off | Buffered changes of all items. When it is used up, an item keeps only its latest change |
| `DefaultSamplingRate` | 1 s | refused | Sampling rate of an item for which the client names none |
| `MinSamplingRate` | 100 ms, or `DefaultSamplingRate` if shorter | off; a request for the fastest rate then gets `DefaultSamplingRate` | Shortest sampling interval, and what a requested rate of 0 comes to without a `SamplingRateReviser`. Not longer than `DefaultSamplingRate` |
| `DefaultSubscriptionPingRate` | 60 s | refused | Used when the client sends a ping rate of 0 or none |
| `MaxSubscriptionPingRate` | 24 h, or `DefaultSubscriptionPingRate` if longer | off | Longest ping rate honored. A subscription of a vanished client can stay for this times `ReapGraceMultiplier`; a client that polls less often than that finds it gone |
| `ReapInterval` | 10 s | refused | How often abandoned subscriptions are looked for |
| `ReapGraceMultiplier` | 2 | refused; so is a value below 1 | A subscription is abandoned after its ping rate times this without a refresh |
| `MaxPolledRefreshWait` | 120 s | refused | Longest hold and wait of a refresh together |
| `StrictHoldTime` | false | | A `HoldTime` further ahead is shortened to `MaxPolledRefreshWait`; with `true` it is a fault `E_INVALIDHOLDTIME` |

Some clients send a sampling rate of 0 whenever their user set none, among them gopcxmlda v1.4.0 for every
item. Without a `SamplingRateReviser` such items are read ten times a second.

### Calls into the backend

| Field | Default | Negative | What it bounds |
| --- | --- | --- | --- |
| `RequestTimeout` | 30 s | refused | Processing of every operation except `SubscriptionPolledRefresh`; the deadline of the backend's context |
| `BackendTimeout` | `RequestTimeout` + 5 s | the calls of `Read`, `Write`, `Browse`, `GetProperties` and `GetStatus` are waited for until they return, see below | A second bound on the wait for one call, see below |
| `PollTimeout` | 30 s | refused | One read for a polled subscription or of watched items; `BackendTimeout` lowers it if that is shorter |
| `StatusCacheTTL` | 250 ms | no caching | How long a status is reused for the state check of other requests. `GetStatus` always asks |
| `ContinuationPointTTL` | 10 min | no expiry | Lifetime of a `Browse` continuation point. None survives a restart |

The calls a request makes (`Read`, `Write`, `Browse`, `GetProperties`, `GetStatus`, and those of
`Subscribe`) are given up after `BackendTimeout` or when the request's context ends, whichever comes first:
after `RequestTimeout`, at its `RequestDeadline`, or when the client is gone. With the default it is
therefore the request that ends the wait; only a value below `RequestTimeout` gives up sooner.
`Subscribe`'s `GetProperties` for the ranges of deadbands is given up earlier still, after 2 seconds, or a
quarter of the time the request has left if that is less. The reads of polling and `WatchItems` get
`PollTimeout`, or `BackendTimeout` if that is less.

The server state that operations other than `GetStatus` need is, while `StatusCacheTTL` is not negative,
fetched apart from any request: `BackendTimeout` ends that fetch and cancels its context, and each request
stops waiting for it when its own context ends. With a negative `StatusCacheTTL` there is no such fetch: every operation calls
`GetStatus` for itself, like the calls above.

With a negative `BackendTimeout`, the calls of `Read`, `Write`, `Browse`, `GetProperties` and `GetStatus`
are waited for until they return, whatever their context says, and so is the fetch of the state; `Subscribe`
still gives its calls up with the request, and polling after `PollTimeout`. If `StatusCacheTTL` is negative
as well, nothing bounds the `GetStatus` before an operation: one that does not return holds the request, and
its `MaxConcurrentRequests` slot, for ever.

### Device load

The server cancels the context of a call that it gives up, and that of the fetch of the state when the fetch
ends: a backend that honours its context leaves nothing behind. Go cannot stop a call, so one that ignores its
context keeps running, and the following counts such calls.

- `MaxConcurrentPolls` counts reads of polled subscriptions and of watched items (`ChangeNotifier`). While
  reads run into their timeout, up to three times as many run. For a device that takes *n* requests at once,
  set `MaxConcurrentBackendCalls` to *n*, see below.
- Reads of subscriptions that go on after their context has ended come on top: up to 24 for one
  subscription, and altogether 4096 or 128 times `MaxConcurrentPolls`, whichever is more.
- `Subscribe` can leave behind up to 1024 reads, 1024 calls for sampling rates and watches, and 128 for
  engineering unit ranges.
- Abandoned calls of `Read`, `Write`, `Browse`, `GetProperties` and `GetStatus` that requests leave behind
  have no limit without `MaxConcurrentBackendCalls`; with it they hold its slots until they return.
- Nor have those of the fetch of the state: while `GetStatus` ignores its context and does not return,
  requests leave behind one more call for each `BackendTimeout` (35 s by default). With a negative
  `BackendTimeout` there is never more than one fetch.

#### One bound for all backend calls

`MaxConcurrentBackendCalls` bounds how many calls are inside the backend of one `Handler` at a time, of all
methods together: `GetStatus`, `Read`, `Write`, `Browse`, `GetProperties`, `ReviseSamplingRates` and
`WatchItems` (the call, not the watch or its events). Two handlers over one device have a bound each. The
default is no bound. A call keeps its slot until the method has returned, also if the server has given it up;
a method that never returns keeps it for ever.

**A call without a slot.** A call that finds no slot free waits, in the order of coming, within the time it
has anyway. One that gets none in that time is not made and ends as if the backend had not answered:
`E_TIMEDOUT` for most. A `Write` says that the items were not written, in most cases with "The items were not
written: the server could not reach the device in time." The log has `the call was not made: no free backend
slot within …`, for polls that keep failing once; where the request's time was already used up, the line is
`the call was not made: context deadline exceeded`; not necessarily where the client ended the wait, by its
`RequestDeadline` or by hanging up. `Shutdown` and `BeginShutdown` end all waiting.
`telemetry.Metrics.ObserveBackendLatency` includes the wait, also of calls that were never made.

**What it costs.** With a small bound one slow call delays every other, and there is no priority: a client's
call waits behind about `MaxConcurrentPolls` polls, and a `Read` waits twice, for the server state and for the
values. In a simulation with a bound of 1, one item that does not answer and five healthy subscriptions, every
client `Read` failed at the default settings, about half with `MaxConcurrentPolls: 1`, and none with a
`PollTimeout` of 2 s in addition. So with a bound of 1:

- set `MaxConcurrentPolls` to 1;
- set `PollTimeout` to little more than the device's slowest answer, well below half of `RequestTimeout`;
- keep `BackendTimeout` well above `PollTimeout`, at least twice as long, since it includes the wait behind a
  poll; the default (35 s) will do.

The price of a short `PollTimeout` is that `WatchItems`, which has no more time than that to get a slot, is
more often not called, and its subscription is then polled. See also [serial
devices](backend-implementation.md#serial-devices) and [limitations](limitations.md#transport-and-operation).

### Connections and timeouts

| Field | Default | Negative | What it bounds |
| --- | --- | --- | --- |
| `BodyReadTimeout` | 30 s | no deadline | Reading a request body. Then 408, and the connection is closed |
| `ResponseWriteTimeout` | 30 s | no deadline | How long a client may take none of its reply. It does not limit a long poll's waiting |
| `ReadHeaderTimeout` | 10 s, or `ReadTimeout` if shorter | refused; not longer than `ReadTimeout` | Reading the headers. It **also bounds the TLS handshake** |
| `ReadTimeout` | 30 s | refused | Headers and body; the handler replaces it with `BodyReadTimeout` for the body |
| `IdleTimeout` | 120 s | refused | An idle keep-alive connection |

`ReadHeaderTimeout`, `ReadTimeout` and `IdleTimeout` apply to `server.NewServer` only. There is no
`http.Server.WriteTimeout`, which would cut long polls short.

A client that reads steadily gets its whole reply if it takes at least 32 KiB per second and 960 KiB per
`ResponseWriteTimeout`, and no reply takes longer than that timeout plus its size at 32 KiB per second (17
minutes for 32 MiB). This assumes the 64 KiB send buffer that `server.Server` sets.

### Policy

| Field | Default | Meaning |
| --- | --- | --- |
| `ReadOnly` | false | Every written item is `E_ACCESS_DENIED`, whatever `Writer` there is (§2.8, p.26) |
| `RequiresFault` | `server.DefaultRequiresFault` | Which operations are refused in which server state |
| `AllowedOrigins` | none | Web origins whose pages may use the server, see [requests from browsers](#requests-from-browsers) |
| `AllowedHosts` | any | Host names by which the server may be addressed |
| `ErrorText` | English texts | Text for a result code in a locale |

`server.DefaultRequiresFault` refuses everything but `GetStatus` with `E_SERVERSTATE` in the state
`failed`, and `Read`, `Write` and `Subscribe` in `suspended` and `noConfig` (§2.6, p.21). A function of your
own can, for example, also refuse writes in `commFault`.

`ErrorText(code, locale)` should return `xmlda.StandardErrorText` or `""` for codes it does not handle. A
server that lists further locales needs it, since the built-in texts are English. It is not asked for a
request refused by `MaxConcurrentRequests` or `MaxConcurrentPolledRefresh`.

### Refused configurations

`New` and `NewServer` check in three steps and return the first that fails. A backend without `Status` or
`Reader` is reported alone. Then the error names all of the following that apply, except the last: entries of
`AllowedOrigins` and `AllowedHosts` are checked last, and only the first bad one is named.

- a negative value for a field marked "refused" above, or `ReapGraceMultiplier` below 1;
- `MaxConcurrentPolledRefresh` not below `MaxConcurrentRequests`, including `MaxConcurrentRequests: 1` with
  the default;
- `MaxItemsPerSubscription` above `MaxTotalSubscribedItems`;
- `MinSamplingRate` above `DefaultSamplingRate`;
- `DefaultSubscriptionPingRate` above `MaxSubscriptionPingRate`;
- `ReadHeaderTimeout` above `ReadTimeout`;
- `MaxResponseBytes` negative while `MaxBufferedBytes` is not, or `MaxBufferedBytes` too small for one
  request;
- an entry of `AllowedOrigins` or `AllowedHosts` that is not of the form below.

## TLS and authentication

A `server.Server` speaks **HTTP/1.1 only**, also with TLS. Set `TLSConfig` for HTTPS; it needs a
certificate (`Certificates`, `GetCertificate` or `GetConfigForClient`). For client certificates, set
`ClientCAs` and `ClientAuth`.

The library has no authentication of its own. `Middleware` wraps the handler and is the place for it, and
for further paths:

```go
srv, err := server.NewServer(":8443", deps, server.Config{})
if err != nil {
	return err
}
srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
srv.Middleware = func(opc http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/opcxmlda", authenticate(opc))
	mux.Handle("/healthz", srv.HealthHandler())
	return mux
}
return srv.Start()
```

The fields are read by `Start` or `Serve`. A `Server` serves once, on one listener; `Serve(ln)` takes a
listener you made and closes it. A middleware that wraps the `http.ResponseWriter` has to give its wrapper an
`Unwrap` method, or `BodyReadTimeout` and `ResponseWriteTimeout` have no effect.

To tell the backend who is asking, put the user into the request's context. Not every backend call belongs
to that user: a status is shared between requests, the polls and watches of a subscription keep the context
values of its `Subscribe`, and whoever knows a `ServerSubHandle` can use the subscription. The handle is
random and is to be treated as a secret.

The specification leaves security to the transport and recommends a way to disable writing (§2.8, pp.25-26).
Without TLS and authentication, anyone who reaches the server can read, and with a `Writer` write.

### Your own http.Server

With `server.New`, the handler still sets the body and write deadlines itself. The rest is yours:

- set `ReadHeaderTimeout` and `IdleTimeout`;
- set a 64 KiB send buffer in `ConnContext` (`(*net.TCPConn).SetWriteBuffer`);
- switch HTTP/2 off (`http.Server.Protocols`), or set `http.HTTP2Config.WriteByteTimeout` to
  `ResponseWriteTimeout`; otherwise a client that stops reading keeps its slots;
- at shutdown, call `Handler.Shutdown(ctx)`, or `BeginShutdown` first, **before** `http.Server.Shutdown`, so
  that waiting refreshes return.

## Requests from browsers

Without a check, any web page opened on a machine that reaches the server could make the browser send it a
`Write`. A request that says, by its `Sec-Fetch-Site` or `Origin` header, that it comes from another origin
is answered 403 before it is read. OPC clients send neither header.

- `AllowedOrigins`: each as `scheme://host[:port]`, no wildcards. Pages of these may call the server and read
  replies (CORS, without credentials). A preflight carries no credentials, so authentication has to let
  `OPTIONS` pass.
- `AllowedHosts`: each as `host` or `host:port`, IPv6 addresses in brackets, no wildcards. Empty accepts any
  `Host` header. Set it where browsers reach a server without authentication: it stops DNS rebinding, which
  the origin check does not.

## Logging, metrics and health

`telemetry.Logger` has `Debug`, `Info`, `Warn` and `Error` with a message and key-value pairs; a
`*slog.Logger` satisfies it. `telemetry.Metrics` is a small interface for counters and durations, see
`go doc ./telemetry Metrics`.

The server does not log request or reply bodies. Entries name operations, items and handles and quote error
texts, and those of the backend or about a malformed request can contain data.

What goes wrong with one item or connection tends to repeat. Such entries are limited: one an hour for each
kind of problem and subject, up to ten subjects of a kind, the rest counted together, with the number
reported later.

Entries for requests refused by a limit or by the origin and host checks, and for requests that cannot be
read, are **not** limited: a client can fill the log with them.

`Server.Stats()` returns counts of subscriptions and requests and the last known backend state.
`Server.HealthHandler()` serves them as JSON to `GET` and `HEAD`: 200, or 503 while shutting down. It never
calls the backend, and `AllowedHosts` does not apply to it.

### TLS failures in the log

A failed handshake appears as `net/http reports a problem with a connection` with the reason in `problem`, as
a warning. They are limited by kind, so that port scans do not fill the log:

| Kind | Typical cause |
| --- | --- |
| `TLS handshake` | noise of clients: closed connections, HTTP sent to HTTPS, no common version or cipher |
| `TLS handshake, certificate of the server` | clients do not accept the server's certificate |
| `TLS handshake, certificate of a client` | a client certificate is missing or refused |
| `TLS handshake, configuration` | the server's certificate or key cannot be used |
| `TLS handshake, callback` | an error of `GetCertificate`, `GetConfigForClient` or `VerifyConnection`, or an unknown reason |
| `TLS handshake, other` | any other `tls:` error |

The kind decides the limit. It is a field only of the later entry with the count. If no client gets in, look for the certificate,
configuration and callback reasons.

`ReadHeaderTimeout` bounds the handshake, so a handshake that stalls is ended after it.

## Stopping

`Server.Shutdown(ctx)` ends all subscriptions, so that waiting refreshes return, then shuts the HTTP server
down; if `ctx` ends first it closes the connections. `Start` and `Serve` return nil after it. See
[getting started](getting-started.md#5-stop-the-server).
