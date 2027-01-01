# LISTEN=address:port sets where the dashboard is served, e.g.
#   make install LISTEN=192.0.2.10:8405
LISTEN ?=
export LISTEN

# One job and a memory limit, because the target is usually a small container.
GO_BUILD = CGO_ENABLED=0 GOMAXPROCS=1 GOMEMLIMIT=160MiB go build -p 1 -trimpath -buildvcs=false -ldflags="-s -w"

.PHONY: build test install replace-old clean

build:
	$(GO_BUILD) -o bin/ ./cmd/...

test:
	go vet ./...
	go test ./...

# Build and install as an OpenRC service. Needs root.
install:
	sh scripts/install.sh

# Install, take over history and address of haproxy-dashboard, and remove it.
replace-old:
	sh scripts/replace-old.sh

clean:
	rm -rf bin
