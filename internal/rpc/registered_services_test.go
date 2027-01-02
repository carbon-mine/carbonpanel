// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"

	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/serverruntime"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// recordingMux captures every pattern the public registry mounts while still
// forwarding to a real ServeMux, so the drift guard sees the actual handler
// registrations rather than a second hand-written list.
type recordingMux struct {
	inner    *http.ServeMux
	patterns []string
}

func (m *recordingMux) Handle(pattern string, handler http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.inner.Handle(pattern, handler)
}

func TestMountedPanelRoutesKeepAuthenticationAndFallback(t *testing.T) {
	srv, err := newRPCServerFixtureWithAuth(t, newTestStore(t), http.NotFoundHandler(), serverruntime.NewAdmissionCoordinator(),
		config.AuthConfig{Local: config.LocalConfig{Enabled: true}})
	require.NoError(t, err)
	require.NoError(t, srv.Start(t.Context()))
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/carbonpanel.v1.AuthService/GetAuthStatus", http.StatusOK},
		{"/carbonpanel.v1.ServerService/ListServers", http.StatusUnauthorized},
		{"/carbonpanel.v1.ServerService/NoSuchMethod", http.StatusNotFound},
		{"/carbonpanel.v1.NodeControlService/ReportHealth", http.StatusNotFound},
		{"/carbonpanel.v1.UserService/ListUsers", http.StatusUnauthorized},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader("{}"))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			require.Equal(t, tc.status, w.Code)
			require.NotContains(t, w.Header().Get("Content-Type"), "text/html")
			if tc.status == http.StatusOK {
				// The panel explicitly removes Connect's default gzip codec.
				require.Empty(t, w.Header().Get("Content-Encoding"))
			}
			if tc.path == "/carbonpanel.v1.UserService/ListUsers" {
				// Unlike ListServers this isn't a polling method. A denial must
				// reach the outer logger before auth short-circuits the call.
				require.True(t, slices.ContainsFunc(srv.log.GetRecentLogs(), func(line string) bool {
					return strings.Contains(line, "RPC ") && strings.Contains(line, tc.path)
				}), "denied RPC bypassed request logging")
			}
		})
	}
}

func sortedUnique(names []string) []string {
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		set[n] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// TestRegisteredConnectServicesMatchesMountedHandlers is the drift guard for
// the gRPC reflection service. It runs the real service-registration path with
// a minimal server and compares the Connect services actually mounted with the
// authoritative RegisteredConnectServices list used by the reflector. Adding a
// handler without updating the list (or vice versa) fails here in CI. RBAC
// permission coverage is checked separately by the descriptor-driven gate in
// internal/rbac/mapping_test.go.
func TestRegisteredConnectServicesMatchesMountedHandlers(t *testing.T) {
	store := newTestStore(t)
	s := &Server{
		store:  store,
		config: &config.Config{},
		log:    logger.New(),
	}
	mux := &recordingMux{inner: http.NewServeMux()}
	s.assembleServices()
	s.connectRoutes.Mount(mux)
	t.Cleanup(s.Close)

	var mounted []string
	for _, pattern := range mux.patterns {
		if name, ok := connectServiceNameFromPath(pattern); ok {
			mounted = append(mounted, name)
		}
	}

	// Discover generated services without using the reflection list as input.
	var descriptors []string
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		if fd.Package() == "carbonpanel.v1" {
			for i := 0; i < fd.Services().Len(); i++ {
				name := string(fd.Services().Get(i).FullName())
				if name != "carbonpanel.v1.NodeControlService" {
					descriptors = append(descriptors, name)
				}
			}
		}
		return true
	})
	sort.Strings(descriptors)
	if len(descriptors) == 0 || !slices.Equal(descriptors, sortedUnique(mounted)) {
		t.Fatalf("generated panel descriptors %v differ from mounts %v", descriptors, mounted)
	}

	want := sortedUnique(RegisteredConnectServices)
	got := sortedUnique(mounted)
	if len(want) != len(got) {
		t.Fatalf("registered service list and mounted handlers differ:\n list: %v\n mux:  %v", want, got)
	}
	for i := range want {
		if want[i] != got[i] {
			t.Fatalf("registered service list and mounted handlers differ:\n list: %v\n mux:  %v", want, got)
		}
	}

	// A duplicate entry in the authoritative list would be silently
	// deduplicated in the comparison above, so reject it explicitly.
	seen := make(map[string]struct{}, len(RegisteredConnectServices))
	for _, name := range RegisteredConnectServices {
		if _, dup := seen[name]; dup {
			t.Errorf("service %q listed more than once in RegisteredConnectServices", name)
		}
		seen[name] = struct{}{}
	}
}
