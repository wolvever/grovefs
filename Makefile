GO ?= go
OUT ?= output
.PHONY: all ci test build bench
all: build
ci: test build
test:
	$(GO) test -mod=readonly ./...
	$(GO) vet ./...
build:
	mkdir -p "$(OUT)/bin"
	$(GO) build -mod=readonly -trimpath -o "$(OUT)/bin/grovefsd" ./cmd/grovefsd
	$(GO) build -mod=readonly -trimpath -o "$(OUT)/bin/grovefs" ./cmd/grovefs
bench:
	GROVEFS_BENCH=1 $(GO) test -count=1 -v -timeout 15m -run 'TestBaseline|TestWorkload' ./server
	$(GO) test -bench . -run '^$$' -benchmem ./server
