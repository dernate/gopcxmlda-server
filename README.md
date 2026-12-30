# gopcxmlda-server

A Go library for building **OPC XML-DA 1.0 servers**. You implement a few interfaces over your data source;
the library does SOAP, XML, the eight operations, subscriptions and limits. It uses the standard library
only.

## Status

Pre-release. The first public beta is in preparation; there is no tagged version yet, and the exported API
can still change. Changes are listed in [CHANGELOG.md](CHANGELOG.md).

The library has not been run against a compliance test suite of the OPC Foundation. What it does
differently from the specification is listed in [limitations](docs/limitations.md), and the clients it is
tested with in [interoperability](docs/interoperability.md).

## Requirements

Go 1.26 or newer.

## Example

A server with one read-only item:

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

type data struct{ start time.Time }

func (d data) GetStatus(context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{
		State:              xmlda.ServerStateRunning,
		StartTime:          d.start,
		ProductVersion:     "0.1.0",
		SupportedLocaleIDs: []string{"en-US"},
	}, nil
}

func (d data) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, item := range items {
		if item.Ref.ItemName != "Temperature" {
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		out[i].Value = backend.ItemSample{
			Value:     xmlda.NewFloat64(21.5),
			Quality:   xmlda.NewGoodQuality(),
			Timestamp: time.Now(),
		}
	}
	return out, nil
}

func main() {
	d := data{start: time.Now()}
	srv, err := server.NewServer(":8080", server.Deps{Backend: backend.Backend{Status: d, Reader: d}}, server.Config{})
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(srv.Start())
}
```

It speaks plain HTTP without authentication, on all interfaces. See
[server configuration](docs/server-configuration.md#tls-and-authentication) before a server with real data
is reachable by others.

## Packages

| Package | Contents |
| --- | --- |
| `server` | the HTTP handler and server, configuration |
| `backend` | the interfaces you implement |
| `backend/backendtest` | a conformance kit for them |
| `xmlda` | values, qualities, result codes and other vocabulary |
| `clock`, `clock/clocktest` | a clock that tests can control |
| `telemetry` | logger and metrics interfaces |
| `examples/basic-server` | a runnable server over in-memory data |

## Documentation

- [Getting started](docs/getting-started.md)
- [Implementing a backend](docs/backend-implementation.md)
- [Server configuration](docs/server-configuration.md)
- [Limitations and deviations](docs/limitations.md)
- [Interoperability](docs/interoperability.md)
- [Protocol support](docs/protocol-support.md)
- [Architecture](docs/architecture/) and [specification notes](docs/specification/)

## Tests

```sh
go build ./...
go vet ./...
go test ./...
go test -race ./...
```

The tests against real clients are in modules of their own, and the schema check of all replies needs
`xmllint`; see [running the tests](docs/interoperability.md#running-the-tests). `go test` runs the fuzz
targets over their seeds only; `scripts/fuzz.sh` fuzzes them, as CI does on every push to `main` and `dev1`
([testing strategy](docs/architecture/testing-strategy.md)).

## The specification

[`docs/OPCDataAccessXMLSpecification.pdf`](docs/OPCDataAccessXMLSpecification.pdf) is the OPC XML-DA 1.0
specification of the [OPC Foundation](https://opcfoundation.org/), copyright OPC Foundation. It is kept
as the reference this implementation follows. It is not covered by the licence of this
repository. The origin and terms of the schema files are described in
[`testdata/schema`](testdata/schema/README.md).

## Licence

MIT, see [LICENSE](LICENSE).
