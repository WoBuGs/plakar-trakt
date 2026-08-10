// Package exporter implements the plakar exporter that restores a snapshot
// back to a Trakt.tv profile. Restores are additive: Trakt's sync endpoints
// only add items, nothing is ever deleted.
package exporter

import (
	"context"

	"github.com/PlakarKorp/kloset/connectors"
	exp "github.com/PlakarKorp/kloset/connectors/exporter"
	"github.com/PlakarKorp/kloset/location"

	"github.com/wobugs/plakar-trakt/trakt"
)

type Exporter struct {
	cfg    *trakt.Config
	client *trakt.Client
}

func init() {
	exp.Register("trakt", 0, NewExporter)
}

func NewExporter(ctx context.Context, opts *connectors.Options, proto string, config map[string]string) (exp.Exporter, error) {
	cfg, err := trakt.ParseConfig(config)
	if err != nil {
		return nil, err
	}
	return &Exporter{cfg: cfg, client: trakt.NewClient(cfg)}, nil
}

func (e *Exporter) Root() string          { return "/" }
func (e *Exporter) Origin() string        { return "trakt.tv" }
func (e *Exporter) Type() string          { return "trakt" }
func (e *Exporter) Flags() location.Flags { return 0 }

func (e *Exporter) Ping(ctx context.Context) error {
	_, err := e.client.Ping(ctx)
	return err
}

func (e *Exporter) Close(ctx context.Context) error { return nil }

func (e *Exporter) Export(ctx context.Context, records <-chan *connectors.Record, results chan<- *connectors.Result) error {
	defer close(results)
	// Filled in by the restore mapping (see transform.go).
	for record := range records {
		results <- record.Ok()
	}
	return nil
}
