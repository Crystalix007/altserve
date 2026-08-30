BINARY := altserve
APP_DIR := build/altserve.app
ICONSET := build/altserve.iconset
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
	rm -rf "$(APP_DIR)" "$(ICONSET)" build/altserve.icns
	mkdir -p "$(APP_DIR)/Contents/MacOS" "$(APP_DIR)/Contents/Resources" "$(ICONSET)"
	cp "bin/$(BINARY)" "$(APP_DIR)/Contents/MacOS/$(BINARY)"
	cp packaging/Info.plist "$(APP_DIR)/Contents/Info.plist"
	# Generate the .icns from the 1024px PNG (macOS-only tooling).
	sips -z 16 16 assets/icon-1024.png --out "$(ICONSET)/icon_16x16.png" >/dev/null
	sips -z 32 32 assets/icon-1024.png --out "$(ICONSET)/icon_16x16@2x.png" >/dev/null
	sips -z 32 32 assets/icon-1024.png --out "$(ICONSET)/icon_32x32.png" >/dev/null
	sips -z 64 64 assets/icon-1024.png --out "$(ICONSET)/icon_32x32@2x.png" >/dev/null
	sips -z 128 128 assets/icon-1024.png --out "$(ICONSET)/icon_128x128.png" >/dev/null
	sips -z 256 256 assets/icon-1024.png --out "$(ICONSET)/icon_128x128@2x.png" >/dev/null
	sips -z 256 256 assets/icon-1024.png --out "$(ICONSET)/icon_256x256.png" >/dev/null
	sips -z 512 512 assets/icon-1024.png --out "$(ICONSET)/icon_256x256@2x.png" >/dev/null
	sips -z 512 512 assets/icon-1024.png --out "$(ICONSET)/icon_512x512.png" >/dev/null
	cp assets/icon-1024.png "$(ICONSET)/icon_512x512@2x.png"
	iconutil -c icns "$(ICONSET)" -o build/altserve.icns
	cp build/altserve.icns "$(APP_DIR)/Contents/Resources/altserve.icns"
	# Ad-hoc sign the bundle so Gatekeeper treats it as a proper app.
	codesign --force -s - "$(APP_DIR)"
	@echo "built $(APP_DIR)"

clean:
	rm -rf ./bin ./build
