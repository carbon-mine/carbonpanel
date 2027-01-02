// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	storage "carbonmine.dev/panel/internal/db"
)

// TestShouldAutoStartOnBoot_SkipsDeepSleeping is the MINE-172 regression guard.
// A deeply-asleep server has a deliberately stopped container, so the old
// "auto_start && !detached" rule resurrected it on every panel restart — burning
// exactly the RAM deep sleep exists to release, and leaving the operator with a
// server they believed was asleep but was in fact running.
func TestShouldAutoStartOnBoot_SkipsDeepSleeping(t *testing.T) {
	srv := &storage.Server{
		Name:          "vanilla-1",
		AutoStart:     true,
		AutoDeepSleep: true,
		Status:        storage.StatusDeepSleep,
	}
	if shouldAutoStartOnBoot(srv) {
		t.Fatal("a deeply-asleep server must never be auto-started on boot")
	}
}

// TestShouldAutoStartOnBoot_StartsOrdinaryServers guards against over-correction:
// the deep-sleep exclusion must not disable auto-start for normal servers.
func TestShouldAutoStartOnBoot_StartsOrdinaryServers(t *testing.T) {
	cases := []struct {
		name string
		srv  *storage.Server
		want bool
	}{
		{"stopped with auto-start enabled", &storage.Server{AutoStart: true, Status: storage.StatusStopped}, true},
		{"running with auto-start enabled", &storage.Server{AutoStart: true, Status: storage.StatusRunning}, true},
		{"starting with auto-start enabled", &storage.Server{AutoStart: true, Status: storage.StatusStarting}, true},
		{"creating is left to the in-flight create", &storage.Server{AutoStart: true, Status: storage.StatusCreating}, false},
		{"auto-start disabled", &storage.Server{AutoStart: false, Status: storage.StatusStopped}, false},
		{"detached servers are left alone", &storage.Server{AutoStart: true, Detached: true, Status: storage.StatusStopped}, false},
		{"paused servers still auto-start", &storage.Server{AutoStart: true, Status: storage.StatusPaused}, true},
		{"nil server is safe", nil, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldAutoStartOnBoot(tc.srv); got != tc.want {
				t.Fatalf("shouldAutoStartOnBoot() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestShouldAutoStartOnBoot_PausedIsNotExcluded documents why paused is treated
// differently from deep sleep: a paused server's container still exists and is
// only cgroup-frozen, so restarting the panel should bring it back, whereas a
// deep-slept container is gone.
func TestShouldAutoStartOnBoot_PausedIsNotExcluded(t *testing.T) {
	srv := &storage.Server{AutoStart: true, Status: storage.StatusPaused}
	if !shouldAutoStartOnBoot(srv) {
		t.Fatal("paused servers must remain eligible for auto-start")
	}
}

// assemblyCallPositions records the first call position of each `receiver.Method`
// in servePanel() so tests can assert composition-root ordering.
func assemblyCallPositions(t *testing.T) map[string]token.Pos {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "app.go", nil, 0)
	if err != nil {
		t.Fatalf("parse app.go: %v", err)
	}

	positions := make(map[string]token.Pos)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "servePanel" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			receiver, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			key := receiver.Name + "." + sel.Sel.Name
			if _, seen := positions[key]; !seen {
				positions[key] = call.Pos()
			}
			if key == "eventBus.Subscribe" && len(call.Args) == 1 {
				handler, ok := call.Args[0].(*ast.SelectorExpr)
				if !ok {
					return true
				}
				handlerReceiver, ok := handler.X.(*ast.Ident)
				if ok && handlerReceiver.Name == "taskScheduler" && handler.Sel.Name == "HandleServerEvent" {
					positions["subscribe-task-scheduler"] = call.Pos()
				}
			}
			return true
		})
	}
	return positions
}

// The owner tests contend through real entrypoints. This guard also ties
// those graphs together: splitting the root into two locally shared gates
// would otherwise pass both sets of contention tests.
func TestPanelPassesOneAdmissionGateToEveryOwner(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "app.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var gate string
	assignments := make(map[string]int)
	calls := map[string]int{"buildRuntime": 0, "rpc.NewServer": 0, "wireReconciler": 0}
	ast.Inspect(file, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range a.Lhs {
				assignments[asName(lhs)]++
			}
			if len(a.Lhs) != 1 || len(a.Rhs) != 1 {
				return true
			}
			if call, ok := a.Rhs[0].(*ast.CallExpr); ok && asName(call.Fun) == "serverruntime.NewAdmissionCoordinator" {
				if gate != "" {
					t.Fatal("multiple gates created in panel assembly")
				}
				gate = asName(a.Lhs[0])
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := asName(call.Fun)
		if _, tracked := calls[name]; tracked {
			calls[name]++
			arg, ok := call.Args[len(call.Args)-1].(*ast.Ident)
			if !ok || gate == "" || arg.Name != gate {
				t.Errorf("%s does not receive the shared gate", name)
			}
		}
		return true
	})
	if gate == "" || assignments[gate] != 1 {
		t.Fatalf("expected exactly one gate assignment, got %v", assignments[gate])
	}
	for name, count := range calls {
		if count != 1 {
			t.Errorf("%s calls = %d, want one", name, count)
		}
	}
}

func asName(expr ast.Expr) string {
	switch v := expr.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return asName(v.X) + "." + v.Sel.Name
	}
	return ""
}

func TestMalformedNodeControlFailsBeforeRuntimeAndRPC(t *testing.T) {
	boot, life := runtimeFixture(t, nil)
	cfg := boot.cfg
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", "0"
	cfg.Storage.DataDir, cfg.Storage.TempDir = t.TempDir(), t.TempDir()
	cfg.Auth.Local.Enabled = true
	cfg.Upload.SessionTTL = 10
	cfg.NodeControl.Enabled = true
	cfg.NodeControl.ListenAddr = "127.0.0.1:0"
	invalid := filepath.Join(t.TempDir(), "invalid.pem")
	if err := os.WriteFile(invalid, []byte("not a certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.NodeControl.ServerCertFile, cfg.NodeControl.ServerKeyFile = invalid, invalid
	cfg.NodeControl.ClientCAFile, cfg.NodeControl.ClientCAKeyFile = invalid, invalid
	err := servePanel(t.Context(), life, boot, nil)
	life.close()
	if err == nil || !strings.Contains(err.Error(), "load node control server certificate") {
		t.Fatalf("expected certificate refusal, got %v", err)
	}
	if _, fresh, err := boot.store.GetProxyConfig(t.Context()); err != nil || !fresh {
		t.Errorf("startup reached runtime: fresh=%v err=%v", fresh, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Storage.DataDir, "recovery.key")); !os.IsNotExist(err) {
		t.Errorf("startup reached RPC initialization: %v", err)
	}
}

func requireCallBefore(t *testing.T, positions map[string]token.Pos, first, second string) {
	t.Helper()
	firstPos, ok := positions[first]
	if !ok {
		t.Fatalf("%s call not found in servePanel", first)
	}
	secondPos, ok := positions[second]
	if !ok {
		t.Fatalf("%s call not found in servePanel", second)
	}
	if firstPos >= secondPos {
		t.Fatalf("%s must run before %s (positions %d, %d)", first, second, firstPos, secondPos)
	}
}

// TestStartupInstallsModUpdatePlannerBeforeEventProducers guards the
// composition-root order. rpc.NewServer installs the shared mod-update planner
// on the scheduler; until that happens an event-triggered policy that fires has
// no executor. Keep the construction before the scheduler subscription, the
// metrics collector start and the scheduler run loop.
func TestStartupInstallsModUpdatePlannerBeforeEventProducers(t *testing.T) {
	positions := assemblyCallPositions(t)
	requireCallBefore(t, positions, "rpc.NewServer", "rpcServer.Start")
	requireCallBefore(t, positions, "rpcServer.Start", "taskScheduler.StartContext")
	requireCallBefore(t, positions, "taskScheduler.StartContext", "subscribe-task-scheduler")
	requireCallBefore(t, positions, "taskScheduler.StartContext", "metricsCollector.Start")
	requireCallBefore(t, positions, "rpc.NewServer", "subscribe-task-scheduler")
	requireCallBefore(t, positions, "rpc.NewServer", "metricsCollector.Start")
}

// TestShutdownStopsMetricsBeforeScheduler guards the LIFO cleanup order at the
// composition root. The scheduler consumes metrics, so the metrics producer must
// stop first: the scheduler's cleanup is registered before the collector
// starts, and the collector's cleanup after it. Stopping the scheduler first
// would leave the metrics producer active under a drained scheduler.
func TestShutdownStopsMetricsBeforeScheduler(t *testing.T) {
	positions := assemblyCallPositions(t)
	requireCallBefore(t, positions, "taskScheduler.Stop", "metricsCollector.Start")
	requireCallBefore(t, positions, "taskScheduler.Stop", "metricsCollector.Stop")
}
