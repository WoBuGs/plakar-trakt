GO	= go
EXT	=

PLAKAR	= plakar
VERSION	?= v0.2.2
VALIDATOR_VERSION = v1.1.9

all: build

build:
	${GO} build -v -o trakt-importer${EXT} ./plugin/importer
	${GO} build -v -o trakt-exporter${EXT} ./plugin/exporter
	${GO} build -v -o trakt-auth${EXT} ./cmd/trakt-auth

package: build
	rm -f trakt_${VERSION}_*.ptar
	${PLAKAR} pkg create ./manifest.yaml ${VERSION}

uninstall:
	-${PLAKAR} pkg rm trakt

# Locally built packages carry no signature: pkg add refuses them without
# -allow-unsigned since Plakar 1.1.5.
install: package
	${PLAKAR} pkg add -allow-unsigned ./trakt_${VERSION}_*.ptar

reinstall: uninstall install

test:
	${GO} test ./...

e2e:
	${GO} test -tags e2e -v ./e2e

lint:
	${GO} vet ./...

check: test

# Manifest and connector schemas, checked by the validator of the official
# integrations.
validate:
	${GO} run github.com/PlakarKorp/pkg/cmd/validator@${VALIDATOR_VERSION} -v repo .

clean:
	rm -f trakt-importer${EXT} trakt-exporter${EXT} trakt-auth${EXT} trakt_*.ptar

.PHONY: all build package uninstall install reinstall test e2e lint check validate clean
