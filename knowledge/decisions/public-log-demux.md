---
type: Decision
title: Former public Docker log demultiplexer
description: Docker log decoding stays independent of RPC types but is now private to Panel.
status: deprecated
owners: [oss-runtime]
code_refs: [internal/platform/dockerlogs, internal/platform/logger/demux.go]
sources:
  - title: Shared file, archive and log primitives
    resource: https://carbonpanel.atlassian.net/browse/OSS-288
---

The [Go module boundary](go-module-boundary.md) supersedes the public import
contract. External callers need their tested revision or a replacement,
not an import from Panel's `internal` tree.

The package `internal/platform/dockerlogs` owns `CopyDockerLogs`, decoding Docker
multiplexed frames with a fixed streaming buffer bounded by `MaxFrameBytes`
(no Panel protobuf or Moby `stdcopy` dependency). Truncated headers or
payloads return `io.ErrUnexpectedEOF`; passing one writer for both streams
preserves frame order.

`internal/platform/logger.CopyDockerLogs` forwards to the same decoder.
Panel's `LogStreamer` and its callers keep their typed log entries.
