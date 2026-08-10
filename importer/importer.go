// Package importer implements the plakar importer for a Trakt.tv profile.
package importer

import (
	"context"

	"github.com/PlakarKorp/kloset/connectors"
	imp "github.com/PlakarKorp/kloset/connectors/importer"
	"github.com/PlakarKorp/kloset/location"

	"github.com/wobugs/plakar-trakt/trakt"
)

type Importer struct {
	cfg    *trakt.Config
	client *trakt.Client
}

func init() {
	imp.Register("trakt", 0, NewImporter)
}

func NewImporter(ctx context.Context, opts *connectors.Options, proto string, config map[string]string) (imp.Importer, error) {
	cfg, err := trakt.ParseConfig(config)
	if err != nil {
		return nil, err
	}
	return &Importer{cfg: cfg, client: trakt.NewClient(cfg)}, nil
}

func (i *Importer) Root() string          { return "/" }
func (i *Importer) Origin() string        { return "trakt.tv" }
func (i *Importer) Type() string          { return "trakt" }
func (i *Importer) Flags() location.Flags { return 0 }

func (i *Importer) Ping(ctx context.Context) error {
	_, err := i.client.Ping(ctx)
	return err
}

func (i *Importer) Close(ctx context.Context) error { return nil }

func (i *Importer) Import(ctx context.Context, records chan<- *connectors.Record, results <-chan *connectors.Result) error {
	defer close(records)
	// Filled in by the snapshot walk (see layout.go / endpoints.go).
	return nil
}
