// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/health"
)

func readinessFixture(db, runtime health.State) health.Readiness {
	now := time.Now()
	in := health.Input{
		StartedAt:      now.Add(-time.Minute),
		CheckedAt:      now,
		StaleAfter:     time.Minute,
		ObservedAt:     now,
		RunningStatus:  "running",
		StartingStatus: "creating",
		Database:       health.Observation{State: db, Source: health.SourceSQLite, ObservedAt: now},
		Runtime:        health.Observation{State: runtime, Source: health.SourceDockerPing, ObservedAt: now},
		Routes:         health.Observation{State: health.StateOK, Source: health.SourceProxy, ObservedAt: now},
		Servers: []health.ServerObservation{{
			ID:        "srv-a",
			Status:    "running",
			UpdatedAt: now.Add(-time.Second),
			Game:      health.Probe{Source: health.SourceSLP, ObservedAt: now.Add(-time.Second), OK: true},
		}},
	}
	return health.ComputeReadiness(in)
}

func TestReadinessHandlerReportsDistinctReadinessLayers(t *testing.T) {
	h := NewReadinessHandler(func(context.Context) health.Readiness {
		return readinessFixture(health.StateOK, health.StateOK)
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz/detail", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var body health.Readiness
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON body %q: %v", rec.Body.String(), err)
	}
	if !body.Ready || !body.RuntimeReady {
		t.Errorf("ready/runtimeReady = %v/%v, want true/true", body.Ready, body.RuntimeReady)
	}
	if body.Status != health.StateOK {
		t.Errorf("status = %s, want ok", body.Status)
	}
	if len(body.Checks) < 5 {
		t.Errorf("checks = %d, want process, database, docker and per-server checks: %s", len(body.Checks), rec.Body.String())
	}
}

func TestReadinessHandlerKeepsAPIReadyWhenDockerIsDown(t *testing.T) {
	h := NewReadinessHandler(func(context.Context) health.Readiness {
		return readinessFixture(health.StateOK, health.StateUnavailable)
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz/detail", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: a Docker outage must not fail the API probe", rec.Code)
	}
	var body health.Readiness
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON body: %v", err)
	}
	if !body.Ready {
		t.Error("API ready = false; DB is healthy, so the API should remain ready")
	}
	if body.RuntimeReady {
		t.Error("runtimeReady = true despite Docker being unavailable")
	}
	if body.Status != health.StateUnavailable {
		t.Errorf("status = %s, want unavailable", body.Status)
	}
}

func TestReadinessHandlerFailsWhenDatabaseIsDown(t *testing.T) {
	h := NewReadinessHandler(func(context.Context) health.Readiness {
		return readinessFixture(health.StateUnavailable, health.StateOK)
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz/detail", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestReadinessHandlerRejectsNonGet(t *testing.T) {
	h := NewReadinessHandler(func(context.Context) health.Readiness {
		return readinessFixture(health.StateOK, health.StateOK)
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, "/readyz/detail", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}
