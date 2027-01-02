---
type: Workflow
title: Add an RPC
description: The order of changes for a new API method, from proto to permission mapping and console client.
status: stable
owners: [oss-runtime]
code_refs:
  - proto/carbonpanel/v1
  - internal/rbac
  - internal/rpc
  - gen/go/carbonpanel/v1
  - web/src/lib/proto
---

# Steps

1. Add the method and messages to the relevant `.proto` file in
   `proto/carbonpanel/v1`.
2. Run `make proto` to regenerate `gen/go` and `web/src/lib/proto`. A backward-compatible
   field on an existing request message (for example
   `OpenStreamRequest.download_session_id`) reuses that procedure's existing
   permission mapping; it still needs positive and negative coverage at the
   service seam.
3. Implement the handler in `internal/rpc/handlers` and the service in
   `internal/rpc/services`.
4. Map the method to a permission in the RBAC layer. A new method is denied by
   default until this exists. The fail-closed enumeration gate in
   `internal/rbac/mapping_test.go` discovers every RPC from the generated
   `carbonpanel.v1` service descriptors; a new method without a mapping fails
   CI. A generated service that is deliberately not mounted as a panel Connect
   handler must be listed as a justified exception in that test.
5. When adding a new *service* (not just a method), add its `ServiceName` to
   `rpc.RegisteredConnectServices` in the same change as the handler
   registration so the gRPC reflector covers it. A drift guard in
   `internal/rpc/registered_services_test.go` fails when the list and the
   mounted handlers differ.
6. Add a positive test and a negative authorization test.
7. Consume the generated TypeScript client in the console. Do not add a
   parallel DTO or an ad-hoc fetch.
8. Run `go test ./...`, `go vet ./...`, and the frontend checks from
   [testing](../testing/verification.md).

# Stop conditions

- The proto change is breaking and there is no compatibility plan.
- The method exposes server files, backups, console output or user
  administration without a permission mapping.
- Only the UI hides the action; the API accepts it.

# Read next

- [RPC contract](../architecture/rpc-contract.md)
- [Fail-closed authorization](../invariants/authz-fail-closed.md)
