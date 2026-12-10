.PHONY: build clean test help

# Build directory for binaries
BUILD_DIR := ./bin
SERVER_BIN := $(BUILD_DIR)/server
TOKENCTL_BIN := $(BUILD_DIR)/tokenctl

# Default target
help:
	@echo "Available targets:"
	@echo "  make build        - Build server and tokenctl binaries to ./bin/"
	@echo "  make build-server - Build server binary only"
	@echo "  make build-tokenctl - Build tokenctl binary only"
	@echo "  make clean        - Remove build artifacts from ./bin/"
	@echo "  make test         - Run all tests"
	@echo "  make dev          - Run server with 'go run' (no binary)"
	@echo "  make dev-watch    - Run server with auto-reload on file changes (requires entr)"

# Create build directory
$(BUILD_DIR):
	@mkdir -p $(BUILD_DIR)

# Build all binaries to ./bin/
build: $(BUILD_DIR) build-server build-tokenctl
	@echo "✓ Build complete: binaries in $(BUILD_DIR)/"

# Build server binary
build-server: $(BUILD_DIR)
	@echo "Building server..."
	@go build -o $(SERVER_BIN) ./cmd/server
	@echo "✓ Server binary: $(SERVER_BIN)"

# Build tokenctl binary
build-tokenctl: $(BUILD_DIR)
	@echo "Building tokenctl..."
	@go build -o $(TOKENCTL_BIN) ./cmd/tokenctl
	@echo "✓ Tokenctl binary: $(TOKENCTL_BIN)"

# Run server with 'go run' (no binary created)
dev:
	@go run ./cmd/server

# Clean build artifacts
clean:
	@echo "Cleaning build artifacts..."
	@rm -rf $(BUILD_DIR)
	@echo "✓ Cleaned"

# Run all tests
test:
	@go test ./...

# Install pre-commit hooks if not already installed
.PHONY: hooks
hooks:
	@command -v pre-commit >/dev/null 2>&1 || { echo "pre-commit not installed; skipping"; exit 0; }
	@pre-commit install

.PHONY: build clean test help dev dev-watch hooks
