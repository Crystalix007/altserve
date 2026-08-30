BINARY := altserve
VERSION ?= 0.1.0
LDFLAGS := -s -w -X github.com/michaelkuc6/alt-serve/internal/cli.version="$(VERSION)"

.PHONY: build test vet fmt app clean

build:
	go build -ldflags "$(LDFLAGS)" -o "bin/$(BINARY)" ./cmd/altserve

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

app: build
	# macOS .app bundle — fleshed out in the menu-bar milestone
	mkdir -p build/altserve.app/Contents/MacOS
	cp "bin/$(BINARY)" "build/altserve.app/Contents/MacOS/$(BINARY)"

clean:
	rm -rf ./bin ./build
