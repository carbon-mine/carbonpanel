// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package httptransport

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMountReusesHandlersAndKeepsSpecificRoutes(t *testing.T) {
	var routes Routes
	calls := 0
	routes.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, "denied", http.StatusUnauthorized)
	})
	routes.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for range 2 {
		mux := http.NewServeMux()
		routes.Mount(mux)
		for path, want := range map[string]int{"/api/private": 401, "/dashboard": 200} {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != want {
				t.Errorf("%s: got %d, want %d", path, w.Code, want)
			}
		}
	}
	if calls != 2 {
		t.Fatalf("shared handler got %d calls, want 2", calls)
	}
}
