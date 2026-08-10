package main

import (
	"os"

	sdk "github.com/PlakarKorp/go-kloset-sdk"

	"github.com/wobugs/plakar-trakt/exporter"
)

func main() {
	sdk.EntrypointExporter(os.Args, exporter.NewExporter)
}
