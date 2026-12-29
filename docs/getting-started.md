# Getting started

This page builds the smallest useful server: one read-only item, served over HTTP. It needs Go 1.26 or
newer and the module `github.com/dernate/gopcxmlda-server`. There is no tagged version; to build against a
clone of the repository that lies next to your project, run in the directory of your project:

```sh
go mod init example.com/myserver
go mod edit -require=github.com/dernate/gopcxmlda-server@v0.0.0 -replace=github.com/dernate/gopcxmlda-server=../gopcxmlda-server
```

For writable items, Browse, GetProperties, pushed subscription changes and a controlled shutdown, see
[`examples/basic-server`](../examples/basic-server/) with its `memorybackend` package.

## 1. The program

A backend is a Go value that gives the server access to the data. Only two interfaces of package `backend`
are required: `StatusProvider` and `Reader`.

```go
package main

import (
	"context"
	"log"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/server"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

type myBackend struct {
	start time.Time
}

func (b *myBackend) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{
		State:              xmlda.ServerStateRunning,
		StartTime:          b.start,
		ProductVersion:     "0.1.0",
		SupportedLocaleIDs: []string{"en-US"},
	}, nil
}

func (b *myBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		if it.Ref.ItemName != "Temperature" {
			out[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrUnknownItemName}
			continue
		}
		out[i] = backend.Result[backend.ItemSample]{Value: backend.ItemSample{
			Value:     xmlda.NewFloat64(21.5),
			Quality:   xmlda.NewGoodQuality(),
			Timestamp: time.Now(),
		}}
	}
	return out, nil
}

func main() {
	b := &myBackend{start: time.Now()}
	be := backend.Backend{Status: b, Reader: b}

	srv, err := server.NewServer(":8080", server.Deps{Backend: be}, server.Config{})
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(srv.Start())
}
```

Save it as `main.go` in a module that requires the library, and start it with `go run .`.

The program listens on port 8080 of all interfaces, over plain HTTP and without authentication. Before a
server with real data is reachable by others, see [server configuration](server-configuration.md).

What matters in it:

- `Read` returns one `backend.Result` for every requested item, in the same order.
- A returned `error` fails the whole request with a SOAP fault. A problem with one item is not such an
  error: it goes into that item's `ResultID` (here `xmlda.ErrUnknownItemName`), and the other items are
  answered as usual.
- A value is an `xmlda.Value`, built by a constructor such as `xmlda.NewFloat64`, `NewInt32`, `NewString`,
  `NewBool` or `NewDateTime`, and read back by the matching accessor (`Float64`, `Int32` and so on).
- What a method returns must not be changed afterwards. Return a new slice on each call.

`server.NewServer` checks the backend and the configuration, so a missing `Status` or `Reader` fails at
start. `server.Deps` also takes a `Clock`, a `Logger` and `Metrics`; left out, they are the real clock and
nothing at all, so **no log is written** until you set a logger. A `*slog.Logger` can be used directly.

## 2. Send a request

Every operation is an HTTP `POST` of a SOAP envelope to the server:

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">
  <soap:Body>
    <Read xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/">
      <Options ClientRequestHandle="example-1" ReturnItemName="true"/>
      <ItemList>
        <Items ItemName="Temperature"/>
        <Items ItemName="NoSuchItem"/>
      </ItemList>
    </Read>
  </soap:Body>
</soap:Envelope>
EOF
```

In the reply, `Temperature` has a `Value` with its type in `xsi:type` (`xsd:double`), and `NoSuchItem` has
the `ResultID` `E_UNKNOWNITEMNAME`. `GetStatus` needs no parameters:

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">
  <soap:Body>
    <GetStatus xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/"/>
  </soap:Body>
</soap:Envelope>
EOF
```

## 3. Add writing, browsing and properties

Each of these is one more interface in `backend.Backend`:

| Field | Interface | Without it |
| --- | --- | --- |
| `Writer` | `backend.Writer` | every written item is answered `E_ACCESS_DENIED` |
| `Browser` | `backend.Browser` | `Browse` is a fault, `E_NOTSUPPORTED` |
| `Properties` | `backend.PropertyReader` | `GetProperties` is a fault, `E_NOTSUPPORTED` |

`Subscribe`, `SubscriptionPolledRefresh` and `SubscriptionCancel` work with `Reader` alone: the server polls
`Read`. A `Reader` that also implements `backend.ChangeNotifier` pushes changes instead. See
[implementing a backend](backend-implementation.md).

## 4. Try the other operations

The example server has the items `Demo/Counter`, `Demo/Temperature`, `Demo/Switch`, `Demo/Message` and
`Demo/Readings`. It accepts writes from anyone who can reach it, so by default it listens on the loopback
interface only. Stop the program of step 1 first, since both use port 8080. From a clone of the repository:

```sh
go run ./examples/basic-server
```

`BASIC_SERVER_ADDR` changes the address. Write a value and have it read back:

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"
    xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <soap:Body>
    <Write xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/" ReturnValuesOnReply="true">
      <ItemList>
        <Items ItemName="Demo/Switch"><Value xsi:type="xsd:boolean">true</Value></Items>
      </ItemList>
    </Write>
  </soap:Body>
</soap:Envelope>
EOF
```

Browse the top level:

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">
  <soap:Body>
    <Browse xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/"/>
  </soap:Body>
</soap:Envelope>
EOF
```

Ask for the properties of an item:

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">
  <soap:Body>
    <GetProperties xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/" ReturnAllProperties="true"
        ReturnPropertyValues="true">
      <ItemIDs ItemName="Demo/Temperature"/>
    </GetProperties>
  </soap:Body>
</soap:Envelope>
EOF
```

Subscribe to the counter:

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">
  <soap:Body>
    <Subscribe xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/" ReturnValuesOnReply="true"
        SubscriptionPingRate="60000">
      <ItemList>
        <Items ItemName="Demo/Counter" ClientItemHandle="counter"/>
      </ItemList>
    </Subscribe>
  </soap:Body>
</soap:Envelope>
EOF
```

The reply has a `ServerSubHandle`. Put it into the refresh, in place of `HANDLE`. The server keeps the
subscription as long as refreshes keep coming: the ping rate of 60000 ms announces one at least every
minute, and a subscription without any for about twice that long is ended.

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">
  <soap:Body>
    <SubscriptionPolledRefresh xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/" ReturnAllItems="true">
      <ServerSubHandles>HANDLE</ServerSubHandles>
    </SubscriptionPolledRefresh>
  </soap:Body>
</soap:Envelope>
EOF
```

`SubscriptionCancel` ends it:

```sh
curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @- <<'EOF'
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">
  <soap:Body>
    <SubscriptionCancel xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/" ServerSubHandle="HANDLE"/>
  </soap:Body>
</soap:Envelope>
EOF
```

## 5. Stop the server

`Shutdown` ends every subscription first, so that a waiting `SubscriptionPolledRefresh` returns at once,
and then stops the HTTP server. `Start` returns nil after a controlled shutdown, so the program must not
exit just because `Start` returned. Replace the last line of `main` by this, and add `os`, `os/signal` and
`syscall` to the imports:

```go
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Start() }()

	select {
	case err := <-serveErr:
		log.Printf("server stopped: %v", err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}
```

## Where to go next

- [Implementing a backend](backend-implementation.md), including the conformance kit that tests it
- [Server configuration](server-configuration.md): limits, TLS, authentication, logging
- [Limitations](limitations.md)
- [Interoperability](interoperability.md): the clients the server is tested with
- [Protocol support](protocol-support.md)
