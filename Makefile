.PHONY: all build build-rsa-keygen-bench build-cli test test-arm test-coverage test-browser test-frontend test-http-client test-http-client-rotate check fmt vet lint clean dev help screenshots build-stockholm-image prepare-stockholm update-static-deps dev-docs dev-docs-tidy hugo

# Load .env if present (simple KEY=VALUE format, no shell quoting)
-include .env

# Go parameters
GOCMD=go
GOBUILD=$(GOCMD) build
GOCLEAN=$(GOCMD) clean
GOTEST=$(GOCMD) test
GOGET=$(GOCMD) get
GOMOD=$(GOCMD) mod
GOFMT=gofmt

# Build parameters
BINARY_NAME=soundtouch-cli
BINARY_PATH=./cmd/$(BINARY_NAME)
SERVICE_NAME=soundtouch-service
SERVICE_PATH=./cmd/$(SERVICE_NAME)
PLAYER_NAME=soundtouch-player
PLAYER_PATH=./cmd/$(PLAYER_NAME)
EXAMPLE_MDNS_NAME=example-mdns
EXAMPLE_MDNS_PATH=./cmd/$(EXAMPLE_MDNS_NAME)
EXAMPLE_UPNP_NAME=example-upnp
EXAMPLE_UPNP_PATH=./cmd/$(EXAMPLE_UPNP_NAME)
SCANNER_NAME=mdns-scanner
SCANNER_PATH=./cmd/$(SCANNER_NAME)
FAVICON_GEN_NAME=favicon-gen
FAVICON_GEN_PATH=./cmd/$(FAVICON_GEN_NAME)
BACKUP_NAME=soundtouch-backup
BACKUP_PATH=./cmd/$(BACKUP_NAME)
BUILD_DIR=./build

# Build flags: strip debug info/DWARF for smaller binaries, remove local paths for reproducibility
BUILDFLAGS=-trimpath -ldflags="-s -w"

# Stockholm frontend preparation (see Dockerfile.stockholm and docs/stockholm-port-guide.md)
# STOCKHOLM_APP_REF can be overridden to pin a specific commit: make build-stockholm-image STOCKHOLM_APP_REF=<sha>
STOCKHOLM_IMAGE    ?= soundcork-stockholm-app
STOCKHOLM_APP_REF  ?= main
STOCKHOLM_ZIP_DIR  ?= $(CURDIR)/stockholm_zip
STOCKHOLM_DIR      ?= $(CURDIR)/stockholm
# URLs baked into stockholm/json/config.json during prepare-stockholm.
# The Go service rewrites these again at startup using SERVER_URL / MARGE_URL,
# so these only matter for static-file-only deployments or when pre-baking is desired.
# Default to localhost:8000 (matches the Go service default).
BACKEND_URL        ?= http://localhost:8000
# STREAMING_URL defaults to BACKEND_URL (no /marge suffix — set to $(BACKEND_URL)/marge for soundcork).
STREAMING_URL      ?= $(BACKEND_URL)
# AUTH_SERVICE_URL defaults to BACKEND_URL; override to point at a different auth endpoint.
AUTH_SERVICE_URL   ?= $(BACKEND_URL)

all: check build

build: build-cli build-service build-player build-examples build-favicon-gen build-backup

build-cli:
	@echo "Building $(BINARY_NAME)..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME) $(BINARY_PATH)

build-service:
	@echo "Building $(SERVICE_NAME)..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SERVICE_NAME) $(SERVICE_PATH)

build-player:
	@echo "Building $(PLAYER_NAME)..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(PLAYER_NAME) $(PLAYER_PATH)

build-examples:
	@echo "Building $(EXAMPLE_MDNS_NAME)..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_MDNS_NAME) $(EXAMPLE_MDNS_PATH)
	@echo "Building $(EXAMPLE_UPNP_NAME)..."
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_UPNP_NAME) $(EXAMPLE_UPNP_PATH)
	@echo "Building $(SCANNER_NAME)..."
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SCANNER_NAME) $(SCANNER_PATH)

build-favicon-gen:
	@echo "Building $(FAVICON_GEN_NAME)..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(FAVICON_GEN_NAME) $(FAVICON_GEN_PATH)

build-backup:
	@echo "Building $(BACKUP_NAME)..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BACKUP_NAME) $(BACKUP_PATH)

build-all: build-linux build-linux-armv7 build-linux-armv5 build-darwin build-windows build-examples-all

build-linux:
	@echo "Building for Linux..."
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)-linux-amd64 $(BINARY_PATH)
	GOOS=linux GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SERVICE_NAME)-linux-amd64 $(SERVICE_PATH)
	GOOS=linux GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BACKUP_NAME)-linux-amd64 $(BACKUP_PATH)

build-linux-armv7:
	@echo "Building for Linux ARMv7 (CGO_ENABLED=0 for kernel 3.14+ compatibility)..."
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SERVICE_NAME)-linux-armv7 $(SERVICE_PATH)
	GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)-linux-armv7 $(BINARY_PATH)
	GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BACKUP_NAME)-linux-armv7 $(BACKUP_PATH)

# ARMv5TE, for old NAS hardware and for ARMv6 boards (Pi 1, Pi Zero) that
# cannot execute the ARMv7 build at all. GOARM=5 emits no VFP instructions, so
# it runs anywhere the ARMv7 build does and in a few places it does not.
build-linux-armv5:
	@echo "Building for Linux ARMv5 (old NAS / ARMv6 boards, CGO_ENABLED=0)..."
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=arm GOARM=5 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SERVICE_NAME)-linux-armv5 $(SERVICE_PATH)
	GOOS=linux GOARCH=arm GOARM=5 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)-linux-armv5 $(BINARY_PATH)
	GOOS=linux GOARCH=arm GOARM=5 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BACKUP_NAME)-linux-armv5 $(BACKUP_PATH)

# Measures RSA key generation on slow hardware, see scripts/rsa-keygen-bench.
build-rsa-keygen-bench:
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/rsa-keygen-bench-linux-armv7 ./scripts/rsa-keygen-bench
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/rsa-keygen-bench-linux-arm64 ./scripts/rsa-keygen-bench

build-darwin:
	@echo "Building for macOS..."
	@mkdir -p $(BUILD_DIR)
	GOOS=darwin GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-amd64 $(BINARY_PATH)
	GOOS=darwin GOARCH=arm64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-arm64 $(BINARY_PATH)
	GOOS=darwin GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SERVICE_NAME)-darwin-amd64 $(SERVICE_PATH)
	GOOS=darwin GOARCH=arm64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SERVICE_NAME)-darwin-arm64 $(SERVICE_PATH)
	GOOS=darwin GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BACKUP_NAME)-darwin-amd64 $(BACKUP_PATH)
	GOOS=darwin GOARCH=arm64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BACKUP_NAME)-darwin-arm64 $(BACKUP_PATH)

build-windows:
	@echo "Building for Windows..."
	@mkdir -p $(BUILD_DIR)
	GOOS=windows GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)-windows-amd64.exe $(BINARY_PATH)
	GOOS=windows GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SERVICE_NAME)-windows-amd64.exe $(SERVICE_PATH)
	GOOS=windows GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(BACKUP_NAME)-windows-amd64.exe $(BACKUP_PATH)

build-examples-all:
	@echo "Building examples for all platforms..."
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_MDNS_NAME)-linux-amd64 $(EXAMPLE_MDNS_PATH)
	GOOS=darwin GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_MDNS_NAME)-darwin-amd64 $(EXAMPLE_MDNS_PATH)
	GOOS=darwin GOARCH=arm64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_MDNS_NAME)-darwin-arm64 $(EXAMPLE_MDNS_PATH)
	GOOS=windows GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_MDNS_NAME)-windows-amd64.exe $(EXAMPLE_MDNS_PATH)
	GOOS=linux GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_UPNP_NAME)-linux-amd64 $(EXAMPLE_UPNP_PATH)
	GOOS=darwin GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_UPNP_NAME)-darwin-amd64 $(EXAMPLE_UPNP_PATH)
	GOOS=darwin GOARCH=arm64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_UPNP_NAME)-darwin-arm64 $(EXAMPLE_UPNP_PATH)
	GOOS=windows GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(EXAMPLE_UPNP_NAME)-windows-amd64.exe $(EXAMPLE_UPNP_PATH)
	GOOS=linux GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SCANNER_NAME)-linux-amd64 $(SCANNER_PATH)
	GOOS=darwin GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SCANNER_NAME)-darwin-amd64 $(SCANNER_PATH)
	GOOS=darwin GOARCH=arm64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SCANNER_NAME)-darwin-arm64 $(SCANNER_PATH)
	GOOS=windows GOARCH=amd64 $(GOBUILD) $(BUILDFLAGS) -o $(BUILD_DIR)/$(SCANNER_NAME)-windows-amd64.exe $(SCANNER_PATH)

test:
	@echo "Running tests..."
	$(GOTEST) -v ./...

# pkg/netcompat's accept4 fallback builds only for linux/arm, so `make test`
# never runs its tests. Run this after touching pkg/netcompat: it cross-compiles
# the tests for ARMv5 and runs them under QEMU. Needs Docker with arm emulation
# (Docker Desktop has it; on Linux, install qemu-user-static/binfmt first).
# Same as the "Test (linux/arm, QEMU)" CI job.
test-arm:
	@echo "Running pkg/netcompat tests for linux/arm/v5 under QEMU..."
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=arm GOARM=5 CGO_ENABLED=0 $(GOTEST) -c -o $(BUILD_DIR)/netcompat-armv5.test ./pkg/netcompat/
	docker run --rm --platform linux/arm/v5 -v "$(CURDIR)/$(BUILD_DIR):/t" busybox:1.36 /t/netcompat-armv5.test -test.v -test.timeout 120s

test-coverage:
	@echo "Running tests with coverage..."
	$(GOTEST) -v -coverprofile=coverage.out ./...
	$(GOCMD) tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report generated: coverage.html"

# Browser-level regression tests for the embedded player's static assets
# (see pkg/service/soundtouchweb/browser_compatibility_test.go) and the admin
# UI's Preact tabs (pkg/service/handlers/admin_*_browser_test.go). Opt-in via
# the "browsertest" build tag, not part of `test`/`check`, since they need a
# Chrome/Chromium binary that chromedp can find on PATH or in a standard
# install location.
test-browser:
	@echo "Running browser-level compatibility tests..."
	$(GOTEST) -tags browsertest -v ./pkg/service/soundtouchweb/... ./pkg/service/handlers/...

# Unit tests for the static JS modules of the embedded player and the admin
# UI (see pkg/service/soundtouchweb/frontend_test/ and
# pkg/service/handlers/frontend_test/), run via Node's built-in test runner.
# Not part of `test`/`check`, since they need a Node binary matching
# package.json's engines field, same reasoning as test-browser needing Chrome.
test-frontend:
	@echo "Running frontend unit tests..."
	node --test pkg/service/soundtouchweb/frontend_test/*.test.mjs pkg/service/handlers/frontend_test/*.test.mjs

check: fmt vet test test-http-client

# Archive any existing tests/integration/testdata/ to a timestamped sibling
# so the next `make test-http-client` starts from a clean slate. Keeps the
# old state around for retrospective debugging — never destructive.
# Run BEFORE test-http-client when fixtures or schemas have changed and
# stale state would otherwise be reused via the compose volume mount.
test-http-client-rotate:
	@if [ -d tests/integration/testdata ]; then \
		archive=tests/integration/testdata_$$(date +%Y%m%d-%H%M%S); \
		mv tests/integration/testdata "$$archive"; \
		echo "Archived existing testdata to $$archive"; \
	else \
		echo "No tests/integration/testdata/ to archive — already fresh."; \
	fi

test-http-client:
	@echo "Starting services with docker compose (waiting for healthchecks)..."
	@docker compose -f docker-compose.yml -f docker-compose.ci.yml up -d --build --wait; \
	UP_EXIT_CODE=$$?; \
	if [ $$UP_EXIT_CODE -ne 0 ]; then \
		echo "docker compose up failed (exit $$UP_EXIT_CODE); dumping container logs:"; \
		docker compose -f docker-compose.yml -f docker-compose.ci.yml logs; \
		docker compose -f docker-compose.yml -f docker-compose.ci.yml down; \
		exit $$UP_EXIT_CODE; \
	fi; \
	echo "Running .http tests..."; \
	docker run --rm --network soundtouch-test-net \
		-v "$(PWD)/tests/integration/http-client:/workdir" \
		jetbrains/intellij-http-client:2026.1 \
		--env-file /workdir/http-client.env.json \
		--env ci \
		/workdir/spotify_registration.http \
		/workdir/amazon_registration.http \
		/workdir/create_account.http \
		/workdir/get_emailaddress.http \
		/workdir/get_customer_profile.http \
		/workdir/post_customer_profile.http \
		/workdir/register_device.http \
		/workdir/post_scmudc_event.http \
		/workdir/get_speaker_auth.http \
		/workdir/get_blacklist.http \
		/workdir/post_alexa_certificate.http \
		/workdir/unsupported_routes.http \
		/workdir/spotify_full_flow.http \
		/workdir/spotify_revoked_refresh.http \
		/workdir/customer_support.http \
		/workdir/power_on.http \
		/workdir/get_bmx_services.http \
		/workdir/get_bmx_services_availability.http \
		/workdir/get_bmx_service_descriptors.http \
		/workdir/get_ced_index.http \
		/workdir/get_sourceproviders.http \
		/workdir/get_software_update.http \
		/workdir/get_soundtouch_updates.http \
		/workdir/get_streaming_token.http \
		/workdir/post_oauth_token.http \
		/workdir/post_oauth_token_amazon.http \
		/workdir/get_provider_settings.http \
		/workdir/tunein_playback_station.http \
		/workdir/post_tunein_report.http \
		/workdir/tunein_favorite.http \
		/workdir/get_orion_station.http \
		/workdir/get_custom_playback.http \
		/workdir/get_media_ding.http \
		/workdir/get_bmx_icon.http \
		/workdir/set_preset_6.http \
		/workdir/get_presets.http \
		/workdir/get_presets_conditional.http \
		/workdir/delete_preset_6.http \
		/workdir/set_preset_5.http \
		/workdir/post_recent.http \
		/workdir/get_recents.http \
		/workdir/get_account_presets.http \
		/workdir/get_account_devices.http \
		/workdir/get_account_sources.http \
		/workdir/delete_source.http \
		/workdir/get_api_versions.http \
		/workdir/post_musicprovider_is_eligible.http \
		/workdir/get_full_account.http \
		/workdir/get_full_account_conditional.http \
		/workdir/pair_account_full.http \
		/workdir/pair_account_live.http \
		/workdir/create_group.http \
		/workdir/get_group.http \
		/workdir/delete_group.http \
		/workdir/rename_device.http \
		/workdir/unregister_device.http \
		--report; \
	EXIT_CODE=$$?; \
	docker compose -f docker-compose.yml -f docker-compose.ci.yml logs; \
	docker compose -f docker-compose.yml -f docker-compose.ci.yml down; \
	exit $$EXIT_CODE

fmt:
	@echo "Formatting code..."
	$(GOFMT) -s -w .

vet:
	@echo "Running go vet..."
	$(GOCMD) vet ./...

lint:
	@echo "Running golangci-lint..."
	@which golangci-lint > /dev/null || (echo "golangci-lint not found. Install with: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest" && exit 1)
	golangci-lint run

tidy:
	@echo "Tidying dependencies..."
	$(GOMOD) tidy

dev: build-cli
	@echo "Starting development CLI..."
	$(BUILD_DIR)/$(BINARY_NAME) -help

dev-service: build-service
	@echo "Starting development service..."
	$(BUILD_DIR)/$(SERVICE_NAME)

dev-service-proxy: build-service
	@echo "Starting development service with proxy..."
	@if [ -z "$(PROXY_URL)" ]; then \
		echo "Usage: make dev-service-proxy PROXY_URL=http://localhost:8001"; \
		exit 1; \
	fi
	PYTHON_BACKEND_URL=$(PROXY_URL) $(BUILD_DIR)/$(SERVICE_NAME)

# Run the service with the Stockholm frontend enabled. Requires that
# `make prepare-stockholm` has been run at least once (the check below
# avoids re-running the Docker container on every dev launch).
dev-service-stockholm: build-service
	@if [ ! -f "$(STOCKHOLM_DIR)/index.html" ]; then \
		echo "Error: Stockholm not prepared at $(STOCKHOLM_DIR)."; \
		echo "Run 'make prepare-stockholm' first (needs stockholm_zip/stockholm.zip)."; \
		exit 1; \
	fi
	@echo "Starting development service with Stockholm enabled from $(STOCKHOLM_DIR)..."
	STOCKHOLM_DIR=$(STOCKHOLM_DIR) $(BUILD_DIR)/$(SERVICE_NAME)

dev-discover: build-cli
	@echo "Running device discovery..."
	$(BUILD_DIR)/$(BINARY_NAME) -discover

dev-info: build-cli
	@echo "Getting device info (requires -host flag)..."
	@if [ -z "$(HOST)" ]; then \
		echo "Usage: make dev-info HOST=192.0.2.10"; \
		exit 1; \
	fi
	$(BUILD_DIR)/$(BINARY_NAME) -host $(HOST) -info

dev-mdns: build-examples
	@echo "Running mDNS discovery example..."
	$(BUILD_DIR)/$(EXAMPLE_MDNS_NAME)

dev-mdns-verbose: build-examples
	@echo "Running mDNS discovery example with verbose logging..."
	$(BUILD_DIR)/$(EXAMPLE_MDNS_NAME) -v

dev-mdns-timeout: build-examples
	@echo "Running mDNS discovery example with custom timeout..."
	@if [ -z "$(TIMEOUT)" ]; then \
		echo "Usage: make dev-mdns-timeout TIMEOUT=10s"; \
		exit 1; \
	fi
	$(BUILD_DIR)/$(EXAMPLE_MDNS_NAME) -timeout $(TIMEOUT) -v

dev-upnp: build-examples
	@echo "Running UPnP/SSDP discovery example..."
	$(BUILD_DIR)/$(EXAMPLE_UPNP_NAME)

dev-upnp-verbose: build-examples
	@echo "Running UPnP/SSDP discovery example with verbose logging..."
	$(BUILD_DIR)/$(EXAMPLE_UPNP_NAME) -v

dev-upnp-timeout: build-examples
	@echo "Running UPnP/SSDP discovery example with custom timeout..."
	@if [ -z "$(TIMEOUT)" ]; then \
		echo "Usage: make dev-upnp-timeout TIMEOUT=10s"; \
		exit 1; \
	fi
	$(BUILD_DIR)/$(EXAMPLE_UPNP_NAME) -timeout $(TIMEOUT) -v

dev-scan-all: build-examples
	@echo "Scanning all mDNS services on network..."
	$(BUILD_DIR)/$(SCANNER_NAME) -v

dev-scan-soundtouch: build-examples
	@echo "Scanning for SoundTouch mDNS services..."
	$(BUILD_DIR)/$(SCANNER_NAME) -service _soundtouch._tcp -v

dev-scan-http: build-examples
	@echo "Scanning for HTTP mDNS services..."
	$(BUILD_DIR)/$(SCANNER_NAME) -service _http._tcp -v

dev-player: build-player
	@echo "Starting web player (default port 8080)..."
	cd cmd/soundtouch-player && ../../$(BUILD_DIR)/$(PLAYER_NAME)

dev-player-port: build-player
	@echo "Starting web player on custom port..."
	@if [ -z "$(PORT)" ]; then \
		echo "Usage: make dev-player-port PORT=8888"; \
		exit 1; \
	fi
	cd cmd/soundtouch-player && ../../$(BUILD_DIR)/$(PLAYER_NAME) -port $(PORT)

dev-backup: build-backup
	@echo "Running backup tool..."
	$(BUILD_DIR)/$(BACKUP_NAME) --help

dev-backup-cloud: build-backup
	@echo "Running cloud backup..."
	$(BUILD_DIR)/$(BACKUP_NAME) cloud

dev-backup-local: build-backup
	@echo "Running local backup (auto-discover)..."
	$(BUILD_DIR)/$(BACKUP_NAME) local --discover

dev-player-host: build-player
	@echo "Starting web player with specific host..."
	@if [ -z "$(HOST)" ]; then \
		echo "Usage: make dev-player-host HOST=192.0.2.10"; \
		exit 1; \
	fi
	cd cmd/soundtouch-player && ../../$(BUILD_DIR)/$(PLAYER_NAME) -host $(HOST)

install: build-cli build-service build-player build-backup
	@echo "Installing binaries to $(GOPATH)/bin..."
	cp $(BUILD_DIR)/$(BINARY_NAME) $(GOPATH)/bin/
	cp $(BUILD_DIR)/$(SERVICE_NAME) $(GOPATH)/bin/
	cp $(BUILD_DIR)/$(PLAYER_NAME) $(GOPATH)/bin/
	cp $(BUILD_DIR)/$(BACKUP_NAME) $(GOPATH)/bin/

update-static-deps:
	@echo "Updating static frontend dependencies..."
	@./scripts/update-static-deps.sh

clean:
	@echo "Cleaning..."
	$(GOCLEAN)
	rm -rf $(BUILD_DIR)
	rm -f coverage.out coverage.html

release: clean check build-all
	@echo "Creating release archive..."
	@mkdir -p $(BUILD_DIR)/release
	@for binary in $(BUILD_DIR)/$(BINARY_NAME)-* $(BUILD_DIR)/$(SERVICE_NAME)-*; do \
		if [ -f "$$binary" ]; then \
			cp "$$binary" $(BUILD_DIR)/release/; \
		fi \
	done
	@echo "Release binaries created in $(BUILD_DIR)/release/"

docker-build:
	@echo "Building Docker image..."
	docker build --target soundtouch-service -t soundtouch-service .

# Stockholm frontend preparation.
# Requires: Docker, internet access (clones github.com/krahl/soundcork-stockholm-app).
# No pre-built image is published; the image must be built locally before running prepare-stockholm.
build-stockholm-image:
	@echo "Building Stockholm preparation image (clones upstream, installs prettier/patch)..."
	docker build \
		--build-arg STOCKHOLM_APP_REF=$(STOCKHOLM_APP_REF) \
		-f Dockerfile.stockholm \
		-t $(STOCKHOLM_IMAGE) \
		.

# Extracts and patches the Stockholm frontend using the upstream container image.
# Requires: build-stockholm-image to have been run, and stockholm_zip/stockholm.zip to be present.
# The resulting stockholm/ directory is used by the soundtouch-service at runtime.
prepare-stockholm:
	@mkdir -p "$(STOCKHOLM_DIR)"
	@[ -f "$(STOCKHOLM_ZIP_DIR)/stockholm.zip" ] || { \
		echo "Error: $(STOCKHOLM_ZIP_DIR)/stockholm.zip not found."; \
		echo "Download the Stockholm zip and place it at stockholm_zip/stockholm.zip first."; \
		exit 1; }
	docker run --rm \
		-e BACKEND_URL=$(BACKEND_URL) \
		-e STREAMING_URL=$(STREAMING_URL) \
		-e AUTH_SERVICE_URL=$(AUTH_SERVICE_URL) \
		-v "$(STOCKHOLM_ZIP_DIR):/app/stockholm_zip:ro" \
		-v "$(STOCKHOLM_DIR):/app/stockholm" \
		--entrypoint bash \
		$(STOCKHOLM_IMAGE) \
		-c 'awk "/^exec java/{exit} {print}" /app/docker-entrypoint.sh | bash'
	@# Patch update-urls.sh: replace the hardcoded ${BACKEND_URL}/marge with
	@# ${STREAMING_URL:-${BACKEND_URL}} so the streaming URL is configurable and
	@# defaults to BACKEND_URL (no /marge suffix) rather than the soundcork convention.
	@script="$(STOCKHOLM_DIR)/json/update-urls.sh"; \
	 awk '{ gsub(/\$$\{BACKEND_URL\}\/marge/, "$${STREAMING_URL:-$${BACKEND_URL}}"); print }' \
	     "$$script" > "$$script.tmp" && mv "$$script.tmp" "$$script"
	@# Restore config.json from the backup that update-urls.sh created.
	@# The Go service rewrites URLs at startup via RewriteConfigURLs, so we start
	@# from the original Bose URLs rather than whatever update-urls.sh produced.
	@[ ! -f "$(STOCKHOLM_DIR)/json/backup.json" ] || \
		cp "$(STOCKHOLM_DIR)/json/backup.json" "$(STOCKHOLM_DIR)/json/config.json"
	@# Patch browse.js: guard against empty browse-path array so that
	@# funcObj.browse.getPath() returning undefined does not throw when the user
	@# has not browsed yet (causes "Now playing error: topLevel" console spam and
	@# aborts the now-playing update handler).
	@sed -i.bak \
		-e 's/: (l()\.topLevel/: ((l() || {}).topLevel/' \
		-e 's/var a = l()\.topLevel,/var a = (l() || {}).topLevel,/' \
		-e 's/E() === 0 || funcObj\.browse\.getPath()\.topLevel/E() === 0 || (funcObj.browse.getPath() || {}).topLevel/' \
		"$(STOCKHOLM_DIR)/js/browse.js" && \
		rm -f "$(STOCKHOLM_DIR)/js/browse.js.bak"
	@# Patch bridge JS: replace hardcoded /api/* paths with __stockholmBase-prefixed
	@# versions so the bridge works when Stockholm is mounted under a base path.
	@# browser_http_proxy.js declares the proxy URL as a top-level constant;
	@# without patching it, requests from a /stockholm/* page hit /api/http-proxy
	@# directly and 404 because the proxy is mounted under the base path.
	@# Also fix resolveWebviewUrl to include the base path when resolving relative URLs.
	@python3 scripts/patch-stockholm-bridge.py \
		"$(STOCKHOLM_DIR)/js/browser_http_proxy.js" \
		"$(STOCKHOLM_DIR)/js/browser_native_bridge.js" \
		"$(STOCKHOLM_DIR)/js/app_comm.js" \
		"$(STOCKHOLM_DIR)/setup/js/app_comm.js"
	@echo "Stockholm frontend prepared at $(STOCKHOLM_DIR)"

docker-run-host:
	@echo "Running Docker container..."
	@echo "Note: --network host is used for discovery (Linux only). For macOS/Windows use port mapping."
	docker run --rm -it --network host -v $$(pwd)/data:/app/data soundtouch-service

docker-run-ports:
	@echo "Running Docker container with port mapping (discovery will be manual)..."
	docker run --rm -it -p 8000:8000 -v $$(pwd)/data:/app/data soundtouch-service

screenshots:
	@echo "Capturing documentation screenshots..."
	@bash scripts/screenshots/run.sh

# Documentation site (Hugo + Hextra via Docker)
# First run: make dev-docs-tidy  (downloads Hextra, writes docs/go.sum)
# Then:      make dev-docs        (http://localhost:1313, live reload)
dev-docs:
	HUGO_PARAMS_GITHASH=$(shell git rev-parse HEAD) docker compose -f docker-compose.docs.yml up

dev-docs-tidy:
	docker compose -f docker-compose.docs.yml run --rm hugo mod tidy --source docs/

# Run any hugo CLI command inside the docs container:
#   make hugo ARGS="version"
#   make hugo ARGS="new content/docs/guides/my-guide.md"
ARGS ?=
hugo:
	docker compose -f docker-compose.docs.yml run --rm hugo --source docs/ $(ARGS)

help:
	@echo "Available targets:"
	@echo "  build         - Build the CLI tool, service, and examples"
	@echo "  build-cli     - Build only the CLI tool"
	@echo "  build-service - Build only the service"
	@echo "  build-backup  - Build only the backup tool"
	@echo "  build-favicon-gen - Build the favicon generator"
	@echo "  build-examples - Build only the example programs"
	@echo "  build-all     - Build for all platforms"
	@echo "  build-linux-armv7 - Build for Linux ARMv7 (kernel 3.14+ compatible, CGO_ENABLED=0)"
	@echo "  build-linux-armv5 - Build for Linux ARMv5 (old NAS / Pi 1 / Pi Zero, CGO_ENABLED=0)"
	@echo "  test          - Run tests"
	@echo "  test-arm      - Run pkg/netcompat tests for linux/arm/v5 under QEMU (needs Docker)"
	@echo "  test-coverage - Run tests with coverage report"
	@echo "  test-browser             - Run browser-level (chromedp) player compatibility tests"
	@echo "  test-frontend            - Run player static JS unit tests (Node's test runner)"
	@echo "  test-http-client         - Run .http integration tests via Docker Compose"
	@echo "  test-http-client-rotate  - Archive tests/integration/testdata/ before a fresh run (non-destructive)"
	@echo "  check         - Run fmt, vet, and tests"
	@echo "  fmt           - Format code"
	@echo "  vet           - Run go vet"
	@echo "  lint          - Run golangci-lint"
	@echo "  tidy          - Tidy dependencies"
	@echo "  dev           - Build and show CLI help"
	@echo "  dev-service   - Build and run service locally"
	@echo "  dev-service-proxy - Build and run service with proxy (PROXY_URL=url required)"
	@echo "  dev-service-stockholm - Build and run service with Stockholm frontend (requires prior 'make prepare-stockholm')"
	@echo "  screenshots   - Capture documentation screenshots (headless Chrome via chromedp)"
	@echo "  dev-docs      - Serve documentation site locally via Docker (http://localhost:1313)"
	@echo "  dev-docs-tidy - Run hugo mod tidy (first run, or after hugo.toml module changes)"
	@echo "  hugo ARGS=... - Run any hugo CLI command via Docker (e.g. make hugo ARGS=version)"
	@echo "  dev-discover  - Build and run device discovery"
	@echo "  dev-info      - Build and get device info (HOST=ip required)"
	@echo "  dev-mdns      - Build and run mDNS discovery example"
	@echo "  dev-mdns-verbose - Build and run mDNS example with detailed logging"
	@echo "  dev-mdns-timeout - Build and run mDNS example with custom timeout (TIMEOUT=10s)"
	@echo "  dev-upnp      - Build and run UPnP/SSDP discovery example"
	@echo "  dev-upnp-verbose - Build and run UPnP example with detailed logging"
	@echo "  dev-upnp-timeout - Build and run UPnP example with custom timeout (TIMEOUT=10s)"
	@echo "  dev-scan-all     - Scan all mDNS services on network"
	@echo "  dev-scan-soundtouch - Scan specifically for SoundTouch mDNS services"
	@echo "  dev-scan-http    - Scan for HTTP mDNS services"
	@echo "  dev-backup       - Build and show backup tool help"
	@echo "  dev-backup-cloud - Build and run cloud backup (prompts for credentials)"
	@echo "  dev-backup-local - Build and run local backup (auto-discover speakers)"
	@echo "  dev-player       - Build and run web player (default port 8080)"
	@echo "  dev-player-port  - Build and run web player on custom port (PORT=8888)"
	@echo "  dev-player-host  - Build and run web player with specific device (HOST=ip)"
	@echo "  install       - Install binaries to GOPATH/bin"
	@echo "  clean         - Clean build artifacts"
	@echo "  release       - Create release binaries"
	@echo "  docker-build  - Build Docker image"
	@echo "  docker-run-host  - Run container with host networking (Linux discovery)"
	@echo "  docker-run-ports - Run container with port mapping (macOS/Windows/No discovery)"
	@echo "  build-stockholm-image - Build Stockholm prep image (requires Docker + internet)"
	@echo "  prepare-stockholm     - Extract and patch Stockholm frontend (requires build-stockholm-image"
	@echo "                          and stockholm_zip/stockholm.zip; see docs/stockholm-port-guide.md)"
	@echo "  help          - Show this help message"
	@echo ""
	@echo "Examples:"
	@echo "  make dev-service"
	@echo "  make dev-service-proxy PROXY_URL=http://192.0.2.50:8001"
	@echo "  make dev-discover"
	@echo "  make dev-info HOST=192.0.2.10"
	@echo "  make dev-mdns"
	@echo "  make dev-mdns-verbose"
	@echo "  make dev-mdns-timeout TIMEOUT=10s"
	@echo "  make dev-upnp"
	@echo "  make dev-upnp-verbose"
	@echo "  make dev-upnp-timeout TIMEOUT=10s"
	@echo "  make dev-scan-all"
	@echo "  make dev-scan-soundtouch"
	@echo "  make dev-player"
	@echo "  make dev-player-port PORT=8888"
	@echo "  make dev-player-host HOST=192.0.2.10"
	@echo "  make test"
	@echo "  make build-all"
