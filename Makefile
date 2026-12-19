OUT_DIR = dist
BINARY ?= $(OUT_DIR)/grafana-image-renderer
GO_BUILD_FLAGS = -buildvcs -ldflags '-s -w -extldflags "-static"'

NIX_SYSTEM ?= $(shell uname -m | sed 's/arm64/aarch64/')-linux
NIX_IMAGE ?= image-renderer-nix

.PHONY: check
check: lint test

.PHONY: image-nix
image-nix: | $(OUT_DIR)
	case "$(NIX_SYSTEM)" in \
		aarch64-linux) platform=linux/arm64 ;; \
		x86_64-linux) platform=linux/amd64 ;; \
		*) printf 'Unsupported NIX_SYSTEM: %s\n' "$(NIX_SYSTEM)" >&2; exit 1 ;; \
	esac; \
	docker build --platform "$$platform" --file nix/Dockerfile.nix \
		--output "type=local,dest=$(OUT_DIR)/nix/$(NIX_SYSTEM)" .
	docker load --input "$(OUT_DIR)/nix/$(NIX_SYSTEM)/image.tar.gz"
	docker tag grafana-image-renderer:nix "$(NIX_IMAGE)"

.PHONY: update-nix-vendor-hash
update-nix-vendor-hash: | $(OUT_DIR)
	GOTOOLCHAIN="go$$(awk '$$1 == "go" {print $$2}' go.mod)" go mod vendor -o "$(OUT_DIR)/vendor"
	hash=$$(nix hash path --type sha256 "$(OUT_DIR)/vendor") && \
		VENDOR_HASH="$$hash" perl -pi -e 's/^(\s*vendorHash = ")[^"]+"/$$1$$ENV{VENDOR_HASH}"/' nix/renderer.nix

.PHONY: test
test:
	go test ./... -timeout=60s

.PHONY: test-acceptance
test-acceptance:
	docker build -t gir .
	IMAGE=gir go test ./tests/acceptance/... -timeout=120s

.PHONY: lint
lint:
	go tool goimports -l .
	golangci-lint run

.PHONY: fix
fix:
	go tool goimports -w .
	golangci-lint run --fix

.PHONY: build
build: $(OUT_DIR)
	CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -o $(BINARY) .

.PHONY: build-all
build-all: build $(OUT_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GO_BUILD_FLAGS) -o $(OUT_DIR)/grafana-image-renderer-linux-amd64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GO_BUILD_FLAGS) -o $(OUT_DIR)/grafana-image-renderer-linux-arm64 .
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build $(GO_BUILD_FLAGS) -o $(OUT_DIR)/grafana-image-renderer-darwin-amd64 .
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GO_BUILD_FLAGS) -o $(OUT_DIR)/grafana-image-renderer-darwin-arm64 .
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build $(GO_BUILD_FLAGS) -o $(OUT_DIR)/grafana-image-renderer-windows-amd64.exe .
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build $(GO_BUILD_FLAGS) -o $(OUT_DIR)/grafana-image-renderer-windows-arm64.exe .

.PHONY: clean
clean:
	rm -rf "$(OUT_DIR)"

.PHONY: docs-dev
docs-dev:
	make -C docs docs

.PHONY: docs
docs:
	make -C docs update vale

.PHONY: all
all: lint build-all test test-acceptance

$(OUT_DIR):
	mkdir -p "$(OUT_DIR)"
