# MCP checks

Owner: `oss-runtime`. Run these commands from the repository root. The last
column lists supported compatibility entry points for existing callers. Keep
those paths and their argument and exit-status contracts when changing the
implementations; no removal is scheduled.

| Check | Command | Supported original command |
| --- | --- | --- |
| Local manifest | `python3 -m scripts.mcp.validate_mcp_server_json` | `python3 scripts/validate_mcp_server_json.py` |
| Immutable image preflight | `python3 -m scripts.mcp.mcp_ghcr_preflight --help` | `python3 scripts/mcp_ghcr_preflight.py --help` |
| Plan packaged smoke without Docker | `python3 -m scripts.mcp.mcp_build_only_packaged_smoke --dry-run` | `python3 scripts/mcp_build_only_packaged_smoke.py --dry-run` |
| Stdio smoke | `python3 -m scripts.mcp.mcp_stdio_smoke --help` | `python3 scripts/mcp_stdio_smoke.py --help` |
| Compiled binary with owned fixture | `python3 -m scripts.mcp.test_mcp_real_binary --binary <PATH>` | `python3 scripts/test_mcp_real_binary.py --binary <PATH>` |
| Strict coverage | `bash scripts/mcp/mcp-full-coverage-gate.sh` | `bash scripts/mcp-full-coverage-gate.sh` |
| Regenerate and compare catalog artifacts | `bash scripts/mcp/mcp-generated-artifacts-check.sh` | `bash scripts/mcp-generated-artifacts-check.sh` |
| Knowledge server smoke | `node scripts/mcp/mcp-smoke.mjs` or `make knowledge-mcp-smoke` | `node scripts/mcp-smoke.mjs` |

Run the offline Python tests with
`python3 -m unittest discover -s scripts/mcp -t . -p 'test_*.py'`.
The [distribution workflow](../../.github/workflows/mcp-dist.yml) also uses
`scripts.mcp.mcp_ghcr_identity` and `scripts.mcp.mcp_ghcr_receipt` internally.
The disposable mock image copies only `mcp_mock_controller.py`; keep it
standalone. See the [smoke runbook](../../docs/testing/runbook-mcp-smoke.md)
for registry and container prerequisites.
