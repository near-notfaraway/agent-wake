.PHONY: build install release download-release

build:
	CGO_ENABLED=1 go build -o agent-wake ./cmd/agent-wake

install:
	CGO_ENABLED=1 go install ./cmd/agent-wake

release:
	sh scripts/build-release.sh

download-release:
	sh scripts/download-release.sh
