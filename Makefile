# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
SHELL := /usr/bin/env bash
export PATH := $(HOME)/ark-dev/go/bin:$(HOME)/.cargo/bin:$(PATH)
export GOPATH := $(HOME)/ark-dev/gopath

.PHONY: hooks check-fast preflight preflight-staged preflight-push preflight-release test-go test-js build build-win tighten-ratchets

hooks:
	bash scripts/dev/install-hooks.sh

check-fast:
	bash scripts/dev/verify_consistency.sh --fast

preflight:
	python3 -B scripts/dev/preflight.py --pr

preflight-staged:
	python3 -B scripts/dev/preflight.py --staged

preflight-push:
	python3 -B scripts/dev/preflight.py --push

preflight-release:
	python3 -B scripts/dev/preflight.py --release

test-go:
	go vet ./... && go test -race ./...

test-js:
	node --test tests/js/*.test.mjs

build:
	go generate ./internal/webui && go build -o bin/infohub ./cmd/infohub

build-win:
	go generate ./internal/webui && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="-s -w" -o bin/InfoHub-go.exe ./cmd/infohub

tighten-ratchets:
	python3 -B scripts/dev/arch_ratchet.py --tighten
