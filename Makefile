# Burl benchmark task: build, test and evaluation entry points.
SHELL := /bin/sh
GO ?= go
ARM ?= starter
CAND ?=
WORKERS ?= 8
EVIDENCE ?= evidence

.PHONY: eval mutants build test fmt vet clean

build:
	cd environment/workspace/burl && $(GO) build ./...
	cd tools/eval && $(GO) build ./...

test:
	cd environment/workspace/burl && $(GO) test -race -count=1 ./...

fmt:
	cd environment/workspace/burl && $(GO) fmt ./...
	cd tools/eval && $(GO) fmt ./...

vet:
	cd environment/workspace/burl && $(GO) vet ./...
	cd tools/eval && $(GO) vet ./...

eval:
	@if [ "$(ARM)" = "candidate" ] && [ -z "$(CAND)" ]; then echo "CAND is required when ARM=candidate"; exit 2; fi
	@cd tools/eval && $(GO) run . -root ../.. -arm "$(ARM)" -cand "$(CAND)" -workers "$(WORKERS)" -out "../../$(EVIDENCE)/$(if $(filter candidate,$(ARM)),candidate,$(ARM)).json" $(if $(filter reference,$(ARM)),-rounds "../../$(EVIDENCE)/bench/rounds.csv",)

mutants:
	@cd tools/eval && $(GO) run . -mode mutants -root ../.. -out "../../$(EVIDENCE)/mutants.json"

clean:
	rm -rf tools/eval/burlgrader

