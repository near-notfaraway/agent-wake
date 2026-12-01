.PHONY: build install release download-release

build:
	CGO_ENABLED=1 go build -o agent-wake ./cmd/agent-wake
ifeq ($(shell uname -s),Darwin)
	swiftc -O internal/wake/trigger/native/macos/main.swift -o agent-wake-system-listener
endif
ifeq ($(shell uname -s),Linux)
	CGO_ENABLED=0 go build -o agent-wake-system-listener ./internal/wake/trigger/native/linux
endif

install:
	CGO_ENABLED=1 go install ./cmd/agent-wake

release:
	sh scripts/build-release.sh

download-release:
	sh scripts/download-release.sh
