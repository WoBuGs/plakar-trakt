package main

import (
	"os"

	"github.com/PlakarKorp/integration-sdk/server"

	"github.com/wobugs/plakar-trakt/importer"
)

func main() {
	server.EntrypointImporter(importer.NewImporter, os.Args)
}
