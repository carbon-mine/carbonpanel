---
type: Decision
title: Explicit configuration path fails closed
description: An explicit -config file or directory is the only location read and a miss stops startup; only an omitted flag searches the default locations and may fall back to defaults.
status: draft
owners: [oss-runtime]
code_refs:
  - internal/config/config.go
  - internal/config/config_path_test.go
  - internal/app/panel/config.go
sources:
  - title: Configuration guide
    resource: ../../website/src/content/docs/configuration.mdx
  - title: Panel database restore runbook
    resource: ../../docs/operations/runbook-panel-db-restore.md
---

# Choice

`config.Load` treats a non-empty path as an explicit operator choice. A
directory means exactly `<dir>/config.yaml` (viper's `config.<ext>` search is
not used), and any other path is read as the configuration file. The target
must be a regular file after following symlinks; a FIFO, device or socket is
refused before it is opened. When nothing is found there, startup and every offline
mode (`-restore-panel-backup`, `-operations`) stop with an error that names
the path. Only an omitted `-config` searches `config.DefaultSearchPaths`
(`.`, `./config`, `/etc/carbon-panel`) and may run on defaults plus
`CARBONPANEL_*` overrides. `parseCommand` detects an explicit flag with
`FlagSet.Visit`. `configure` refuses an explicit blank path before loading.
`configureLogger` logs `Config.Source()` or warns when no file was found.

# Alternatives

The previous behaviour passed the path to viper's `AddConfigPath`, so a file
path was searched as a directory. The panel found nothing and silently
started on defaults: `0.0.0.0:8080`, the default Docker socket and the default
`database.path`, which a mistyped restore command would also target.
Accepting only directories would keep the old documented contract but leave
the documented file-path examples broken. A warning without failing would
still start a panel the operator did not configure.

# Consequence

Do not reintroduce fallback after an explicit path. Packaged images run with
no `-config` and keep the default search; `TestDefaultSearchPathsUnchanged`
pins that list. Tests of the no-flag mode call `loadFrom` with a temporary
search list so the host's working directory and `/etc` cannot leak in.
