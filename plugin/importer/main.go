package main

import (
	"os"

	sdk "github.com/PlakarKorp/go-kloset-sdk"

	"github.com/wobugs/plakar-trakt/importer"
)

func main() {
	sdk.EntrypointImporter(os.Args, importer.NewImporter)
}
