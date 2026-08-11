GO	= go
EXT	=

PLAKAR	= plakar
VERSION	= v0.2.0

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

install: package
	${PLAKAR} pkg add ./trakt_${VERSION}_*.ptar

reinstall: uninstall install

test:
	${GO} test ./...

e2e:
	${GO} test -tags e2e -v ./e2e

lint:
	${GO} vet ./...

check: test

clean:
	rm -f trakt-importer${EXT} trakt-exporter${EXT} trakt-auth${EXT} trakt_${VERSION}*.ptar

.PHONY: all build package uninstall install reinstall test e2e lint check clean
