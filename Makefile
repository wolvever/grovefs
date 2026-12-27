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
	$(GO) build -mod=readonly -trimpath -o "$(OUT)/bin/packfsd" ./cmd/packfsd
	$(GO) build -mod=readonly -trimpath -o "$(OUT)/bin/packfs" ./cmd/packfs
bench:
	PACKFS_BENCH=1 $(GO) test -count=1 -v -timeout 15m -run 'TestBaseline|TestWorkload' ./server
	$(GO) test -bench . -run '^$$' -benchmem ./server
