// Command consumer is the program of docs/getting-started.md. See go.mod for
// why it is here.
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
	be := backend.Backend{
		Status: &myBackend{start: time.Now()},
		Reader: &myBackend{start: time.Now()}, // same value in practice; split here only for illustration
	}

	srv, err := server.NewServer(":8080", server.Deps{Backend: be}, server.Config{})
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(srv.Start())
}
