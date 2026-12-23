package main

import (
	"os"

	"github.com/PlakarKorp/integration-sdk/server"

	"github.com/wobugs/plakar-trakt/exporter"
)

func main() {
	server.EntrypointExporter(exporter.NewExporter, os.Args)
}
