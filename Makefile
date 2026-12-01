.DEFAULT_GOAL := help

GO ?= go
FLUTTER ?= flutter
MESON ?= meson
DOTNET ?= dotnet
SHELL := /bin/bash

UNAME_S := $(shell uname -s 2>/dev/null || echo Windows)
ifeq ($(OS),Windows_NT)
  IS_WINDOWS := 1
else ifneq (,$(findstring MINGW,$(UNAME_S))$(findstring MSYS,$(UNAME_S))$(findstring CYGWIN,$(UNAME_S)))
  IS_WINDOWS := 1
endif

ifeq ($(strip $(JAVA_HOME)),)
  DETECTED_JDK := $(firstword $(wildcard $(HOME)/.local/jdks/jdk-* /usr/lib/jvm/java-17-openjdk* /usr/lib/jvm/default-java))
  ifneq ($(strip $(DETECTED_JDK)),)
    export JAVA_HOME := $(DETECTED_JDK)
    export PATH := $(JAVA_HOME)/bin:$(PATH)
  endif
endif

LINUX_BUILD_DIR := apps/linux/builddir
LINUX_DAEMON_BIN := $(LINUX_BUILD_DIR)/dropzone-daemon
LINUX_UI_BIN := $(LINUX_BUILD_DIR)/dropzone-ui
WIN_DAEMON_BIN := desktop/daemon/dropzone-daemon.exe

BENCH_TMP := $(shell if [ -d /dev/shm ] && [ -w /dev/shm ]; then echo /dev/shm; else echo /tmp; fi)

.PHONY: help \
	run-linux build-linux run-linux-daemon \
	run-android build-android build-android-release \
	run-windows build-windows build-windows-daemon \
	run-macos build-macos-core \
	test test-go test-android test-cross bench clean

help:
	@echo "DropZone platform & verification commands:"
	@echo ""
	@echo "  Run apps:"
	@echo "    make run-linux              Build & launch Linux GTK4 UI (auto-spawns daemon)"
	@echo "    make run-linux-daemon       Build & run Linux Go daemon in foreground"
	@echo "    make run-android [DEVICE=]  Build & run Flutter/Kotlin app on Android device"
	@echo "    make run-windows            Build & launch Windows WinUI 3 app (Windows host)"
	@echo "    make run-macos              Check macOS app status (planned; see apps/macos/README.md)"
	@echo ""
	@echo "  Build targets:"
	@echo "    make build-linux            Build Linux daemon + GTK4 UI"
	@echo "    make build-android          Build Android debug APK"
	@echo "    make build-android-release  Build Android release APK"
	@echo "    make build-windows          Build Windows daemon, BLE helper & WinUI 3 app"
	@echo "    make build-windows-daemon   Cross-compile Windows Go daemon (dropzone-daemon.exe)"
	@echo "    make build-macos-core       Cross-compile shared Go core for macOS (amd64/arm64)"
	@echo ""
	@echo "  Test & benchmark:"
	@echo "    make test                   Run Go tests, Android checks/tests, and cross-builds"
	@echo "    make test-go                Run all Go unit & integration tests (-race)"
	@echo "    make test-android           Run Flutter analyze/tests & Android JUnit tests"
	@echo "    make test-cross             Verify Go cross-compilation (linux, windows, darwin)"
	@echo "    make bench                  Run Go transfer throughput benchmarks"
	@echo "    make clean                  Remove local build artifacts"

# ---------------------------------------------------------------------------
# Linux (GTK4 + Libadwaita UI + Go daemon)
# ---------------------------------------------------------------------------
build-linux:
	@if [ ! -f "$(LINUX_BUILD_DIR)/build.ninja" ]; then \
		$(MESON) setup "$(LINUX_BUILD_DIR)" apps/linux; \
	fi
	$(MESON) compile -C "$(LINUX_BUILD_DIR)"
	$(GO) build -o "$(LINUX_DAEMON_BIN)" ./desktop/daemon

run-linux: build-linux
	PATH="$(CURDIR)/$(LINUX_BUILD_DIR):$$PATH" ./$(LINUX_UI_BIN)

run-linux-daemon:
	@mkdir -p "$(LINUX_BUILD_DIR)"
	$(GO) build -o "$(LINUX_DAEMON_BIN)" ./desktop/daemon
	./$(LINUX_DAEMON_BIN)

# ---------------------------------------------------------------------------
# Android (Flutter + Kotlin native engine)
# ---------------------------------------------------------------------------
run-android:
	cd apps/android && $(FLUTTER) run $(if $(DEVICE),-d $(DEVICE),)

build-android:
	cd apps/android && $(FLUTTER) build apk --debug

build-android-release:
	cd apps/android && $(FLUTTER) build apk --release

# ---------------------------------------------------------------------------
# Windows (WinUI 3 + BLE helper + Go daemon)
# ---------------------------------------------------------------------------
build-windows-daemon:
	GOOS=windows GOARCH=amd64 $(GO) build -o "$(WIN_DAEMON_BIN)" ./desktop/daemon

build-windows: build-windows-daemon
ifdef IS_WINDOWS
	$(DOTNET) build desktop/windows/ble-helper/DropZone.BleHelper.csproj -c Release
	$(DOTNET) build apps/windows/DropZone.Windows.csproj -c Release -p:Platform=x64
else
	@echo "Error: WinUI 3 (apps/windows/DropZone.Windows.csproj) must be built on Windows." >&2
	@echo "Note: dropzone-daemon.exe was cross-compiled to $(WIN_DAEMON_BIN)." >&2
	@exit 1
endif

run-windows: build-windows
ifdef IS_WINDOWS
	$(DOTNET) run --project apps/windows/DropZone.Windows.csproj -c Release -p:Platform=x64 --no-build
else
	@echo "Error: make run-windows must be executed on a Windows host." >&2
	@exit 1
endif

# ---------------------------------------------------------------------------
# macOS (core Go compatibility only; native SwiftUI app not yet implemented)
# ---------------------------------------------------------------------------
build-macos-core:
	GOOS=darwin GOARCH=amd64 $(GO) build ./core/...
	GOOS=darwin GOARCH=arm64 $(GO) build ./core/...

run-macos:
	@echo "macOS native app (apps/macos) is not yet implemented — see apps/macos/README.md." >&2
	@echo "Run 'make build-macos-core' to verify shared Go core compilation on darwin." >&2
	@exit 1

# ---------------------------------------------------------------------------
# Tests, Benchmarks & Cleanup
# ---------------------------------------------------------------------------
test-go:
	$(GO) test -race -count=1 ./...

test-android:
	cd apps/android && $(FLUTTER) analyze && $(FLUTTER) test
	cd apps/android/android && ./gradlew testDebugUnitTest

test-cross: build-macos-core
	GOOS=linux GOARCH=amd64 $(GO) build ./core/... ./desktop/...
	GOOS=windows GOARCH=amd64 $(GO) build ./core/... ./desktop/...

test: test-go test-android test-cross

bench:
	TMPDIR="$(BENCH_TMP)" DZ_BENCH_BYTES=209715200 $(GO) test -run '^$$' -bench BenchmarkThroughput -benchtime=1x -count=2 ./core/transfer
	TMPDIR="$(BENCH_TMP)" DZ_BENCH_FILES=1000 DZ_BENCH_BYTES=104857600 $(GO) test -run '^$$' -bench BenchmarkThroughput -benchtime=1x -count=2 ./core/transfer

clean:
	@if [ -f "$(LINUX_BUILD_DIR)/build.ninja" ]; then \
		$(MESON) compile -C "$(LINUX_BUILD_DIR)" --clean; \
	fi
	rm -f "$(LINUX_DAEMON_BIN)" "$(WIN_DAEMON_BIN)"
	rm -rf apps/windows/bin apps/windows/obj desktop/windows/ble-helper/bin desktop/windows/ble-helper/obj
