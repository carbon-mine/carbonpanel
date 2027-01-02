// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"carbonmine.dev/panel/internal/buildinfo"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
)

type bootstrap struct {
	cfg              *config.Config
	log              *logger.Logger
	store            *storage.Store
	dockerClient     *docker.Client
	poolOwnsClient   bool
	printRecoveryKey bool
}

type commandOptions struct {
	showVersion        bool
	configPath         string
	configExplicit     bool
	restorePanelBackup string
	printRecoveryKey   bool
	operationsCommand  string
	operationID        string
	operationNote      string
	operationsForce    bool
	healthcheckProbe   bool
	serverID           string
}

func parseCommand(args []string) (commandOptions, error) {
	var opts commandOptions
	flags := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	flags.BoolVar(&opts.showVersion, "version", false, "Print version and build information, then exit")
	flags.StringVar(&opts.configPath, "config", "",
		"Configuration file, or a directory containing config.yaml. When omitted, config.yaml is searched for in ., ./config and /etc/carbon-panel; when given, the panel refuses to start if it is not found")
	flags.StringVar(&opts.restorePanelBackup, "restore-panel-backup", "",
		"Restore the panel database from a snapshot and exit; the panel must be stopped")
	flags.BoolVar(&opts.printRecoveryKey, "print-recovery-key", false,
		"Print the recovery key to stderr on startup (off by default: the key bypasses authentication)")
	flags.StringVar(&opts.operationsCommand, "operations", "",
		"Maintenance command, then exit: list, resolve, ports, or release-port. resolve releases a lifecycle lock and does not change containers; an active staged discard is refused unless -force is given. release-port frees host ports left by a detached server and does not stop containers or delete files")
	flags.StringVar(&opts.operationID, "operation-id", "", "Operation id for -operations resolve")
	flags.StringVar(&opts.operationNote, "operation-note", "", "Note stored when -operations resolve releases a lock")
	flags.BoolVar(&opts.operationsForce, "force", false, "With -operations resolve, release an active staged discard without reconciling its batch; startup reconciliation will then not run for it")
	flags.BoolVar(&opts.healthcheckProbe, "healthcheck", false,
		"Request /healthz from the panel running with this configuration, then exit: 0 when it answers 200, 1 otherwise. For container health checks; the image has no shell or wget")
	flags.StringVar(&opts.serverID, "server-id", "", "Server id for -operations release-port")
	if err := flags.Parse(args); err != nil {
		return opts, err
	}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			opts.configExplicit = true
		}
	})
	opts.operationsCommand = strings.TrimSpace(opts.operationsCommand)
	return opts, nil
}

// configure returns a nil bootstrap and the process exit code for one-shot
// commands and startup failures. The caller closes life on every exit path.
func configure(ctx context.Context, life *lifecycle, args []string) (*bootstrap, int) {
	opts, err := parseCommand(args)
	if err == flag.ErrHelp {
		return nil, 0
	}
	if err != nil {
		return nil, 2
	}
	if opts.showVersion {
		fmt.Println(buildinfo.String("carbon-panel"))
		return nil, 0
	}

	// Load configuration. An explicit -config must resolve to a file; only an
	// omitted flag searches the default locations (see config.Load).
	if opts.configExplicit && strings.TrimSpace(opts.configPath) == "" {
		fmt.Fprintln(os.Stderr, "Failed to load configuration: -config was given an empty path")
		return nil, 1
	}
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load configuration: %v\n", err)
		return nil, 1
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "Configuration validation failed: %v\n", err)
		return nil, 1
	}

	if opts.healthcheckProbe {
		if err := runHealthcheck(cfg.Server.Host, cfg.Server.Port); err != nil {
			fmt.Fprintf(os.Stderr, "Health check failed: %v\n", err)
			return nil, 1
		}
		return nil, 0
	}

	log := configureLogger(life, cfg)
	// Offline maintenance: restore the panel database from a snapshot and exit.
	if opts.restorePanelBackup != "" {
		if err := storage.RestorePanelDatabase(cfg.Database.Path, opts.restorePanelBackup); err != nil {
			log.Error("Panel database restore failed: %v", err)
			return nil, 1
		}
		log.Info("Panel database restored from %s (previous database kept at %s.pre-restore)", opts.restorePanelBackup, cfg.Database.Path)
		return nil, 0
	}

	// Refuse to start with no authentication provider unless the operator
	// explicitly opted in. Without this guard the panel would synthesise an
	// admin identity for every caller (fail-open). Maintenance commands do
	// not serve the API, so they may run against a database whose auth
	// providers are unset.
	if opts.operationsCommand == "" && !cfg.Auth.Local.Enabled && !cfg.Auth.OIDC.Enabled && !cfg.Auth.AllowNoAuth {
		log.Error("No authentication provider is enabled (auth.local.enabled=false, auth.oidc.enabled=false). " +
			"Enable local auth or OIDC, or set auth.allow_no_auth=true if this panel is intentionally unauthenticated.")
		return nil, 1
	}

	if err := prepareStorage(storageDirs(cfg), log); err != nil {
		log.Error("%v", err)
		return nil, 1
	}
	boot := &bootstrap{cfg: cfg, log: log, printRecoveryKey: opts.printRecoveryKey}
	if err := boot.openResources(ctx, life, opts); err != nil {
		log.Error("%v", err)
		return nil, 1
	}
	if opts.operationsCommand != "" {
		return nil, 0
	}
	return boot, 0
}

func configureLogger(life *lifecycle, cfg *config.Config) *logger.Logger {
	logConfig := &logger.Config{
		Enabled:    cfg.Logging.Enabled,
		FilePath:   cfg.Logging.FilePath,
		MaxSize:    cfg.Logging.MaxSize,
		MaxBackups: cfg.Logging.MaxBackups,
		MaxAge:     cfg.Logging.MaxAge,
		Compress:   cfg.Logging.Compress,
	}
	log := logger.NewWithConfig(logConfig)
	life.deferClose(func() {
		docker.SetTransitionWarner(nil)
		_ = log.Close()
	})
	docker.SetTransitionWarner(log.Warn)
	if src := cfg.Source(); src != "" {
		log.Info("Configuration loaded from %s", src)
	} else {
		log.Warn("No config.yaml found in %s; using defaults and CARBONPANEL_* environment variables", strings.Join(config.DefaultSearchPaths, ", "))
	}
	return log
}
