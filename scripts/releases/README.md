# Release commands

Owner: **oss-runtime (Release)**. Run from the repository root. The following
launchers remain supported while documented or used by retained workflows.
They resolve their own checkout and preserve the caller's working directory.

| Command | Implementation | Purpose |
| --- | --- | --- |
| `python scripts/release.py` | [release.py](release.py) | Verify, package and publish Panel releases |
| `python scripts/docs_publication_gate.py` | [docs_publication_gate.py](docs_publication_gate.py) | Qualify Pages evidence and prior deployments |
| `python scripts/dockerhub_description.py` | [dockerhub_description.py](dockerhub_description.py) | Generate and check the Hub description |
| `python scripts/docker_readable_aliases.py` | [docker_readable_aliases.py](docker_readable_aliases.py) | Validate the historical alias inventory |
| `python scripts/historical_version_proposal.py` | [historical_version_proposal.py](historical_version_proposal.py) | Audit the proposed historical version mapping |

Use `--help` for arguments. See [release operations](../../docs/releases/README.md)
for publication rules. The launchers are not import paths: use
`from scripts.releases import release` and the corresponding package modules.

Internal recovery and registry jobs run `python -m scripts.releases.<module>`
for `stable_recovery`, `nightly_recovery` and `registry_mirror`. Manual Hub
cleanup uses `python -m scripts.releases.dockerhub_tag_cleanup`. The disposable
upgrade and server archive workflows own `upgrade_rehearsal_ci.py`,
`rehearse_upgrade.py`, `qualify-server-archive-hosted.sh`, its Node drivers and
`server_archive_rehearsal_ci.py`. Run their offline tests as modules, e.g.
`python -m unittest scripts.releases.test_upgrade_rehearsal_ci`.
