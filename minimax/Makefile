# Build the minimax-provider plugin as a c-shared library.
#
# Produces build/minimax-provider.so on Linux, .dylib on macOS and .dll on
# Windows. The host loads the file by the name recorded in registry.json, so the
# release pipeline renames it to <id>-v<version> afterwards.
PLUGIN_ID := minimax-provider
VERSION   := $(shell cat VERSION)

UNAME_S := $(shell uname -s)
ifeq ($(UNAME_S),Darwin)
  EXT := dylib
else ifeq ($(OS),Windows_NT)
  EXT := dll
else
  EXT := so
endif

PLUGIN_SO := build/$(PLUGIN_ID)-v$(VERSION)-debug.$(EXT)

.PHONY: all test vet clean

all: $(PLUGIN_SO)

$(PLUGIN_SO): $(shell find . -name '*.go') internal/plugin/panel.html go.mod
	@mkdir -p build
	CGO_ENABLED=1 go build -trimpath -buildvcs=false -buildmode=c-shared -o $(PLUGIN_SO) .
	@rm -f build/$(PLUGIN_ID)-v$(VERSION)-debug.h

vet:
	go vet ./...

test:
	go test ./...

clean:
	rm -rf build
