FROM golang:1.24-bookworm

# The task runs fully offline: only the Go standard library is used and the
# synthetic origin lives inside the workspace and tests.
ENV GOMAXPROCS=4
WORKDIR /workspace/burl

COPY workspace/ /workspace/

ENV GOFLAGS=-mod=mod

