.PHONY: build build-listener install release

LISTENER ?= agent-wake-system-listener

build:
	CGO_ENABLED=1 go build -o agent-wake ./cmd/agent-wake
	$(MAKE) build-listener

build-listener:
ifeq ($(shell uname -s),Darwin)
	swiftc -O internal/wake/trigger/native/macos/main.swift -o "$(LISTENER)"
endif
ifeq ($(shell uname -s),Linux)
	CGO_ENABLED=0 go build -o "$(LISTENER)" ./internal/wake/trigger/native/linux
endif

install:
	CGO_ENABLED=1 go install ./cmd/agent-wake

release:
	sh scripts/build-release.sh
