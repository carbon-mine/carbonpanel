// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"carbonmine.dev/panel/internal/health"
)

// NewReadinessHandler returns the structured readiness projection.
//
// This is an additive diagnostic endpoint next to the lightweight /readyz
// probe. /readyz keeps its existing status code and payload; this endpoint
// exposes per-check status, freshness and a short reason so consumers can
// distinguish API readiness from Docker/runtime availability and from fresh
// game-level playability evidence.
//
// A failed database makes the response 503. A down Docker daemon, a starting
// server or a running container without game evidence is reported in the body
// while the API itself stays ready (200): those layers must be actionable
// without restarting the API.
func NewReadinessHandler(collect func(context.Context) health.Readiness) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		readiness := collect(ctx)

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(readiness.HTTPStatus())
		_ = json.NewEncoder(w).Encode(readiness)
	}
}
