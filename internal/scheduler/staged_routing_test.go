// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package scheduler

import (
	"context"
	"errors"
	"testing"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/staging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublishStagedBatchRefreshesRouting(t *testing.T) {
	ctx := context.Background()
	var refreshed []string
	s := &Scheduler{}
	s.SetRouteRefresher(func(_ context.Context, serverID string) error {
		refreshed = append(refreshed, serverID)
		return nil
	})

	server := &storage.Server{ID: "routing-server"}
	require.NoError(t, s.publishStagedBatch(ctx, server, staging.Plan{RoutingChanged: true}))
	assert.Equal(t, []string{"routing-server"}, refreshed)
}

func TestPublishStagedBatchSkipsRefreshWithoutRouting(t *testing.T) {
	ctx := context.Background()
	s := &Scheduler{}
	s.SetRouteRefresher(func(context.Context, string) error {
		t.Fatal("routing refresher ran for a batch without routing")
		return nil
	})

	require.NoError(t, s.publishStagedBatch(ctx, &storage.Server{ID: "config-only"}, staging.Plan{Restart: true}))
}

func TestPublishStagedBatchRequiresRoutingRefresher(t *testing.T) {
	ctx := context.Background()
	s := &Scheduler{}

	err := s.publishStagedBatch(ctx, &storage.Server{ID: "routing-server"}, staging.Plan{RoutingChanged: true})
	require.ErrorContains(t, err, "routing refresh is not configured")
}

func TestPublishStagedBatchRefusesUnchangedListener(t *testing.T) {
	ctx := context.Background()
	errListener := errors.New("listener still serves the old route")
	s := &Scheduler{}
	s.SetRouteRefresher(func(context.Context, string) error { return errListener })

	err := s.publishStagedBatch(ctx, &storage.Server{ID: "routing-server"}, staging.Plan{RoutingChanged: true})
	require.ErrorIs(t, err, errListener)
	assert.False(t, staging.IsUncertainPublish(err), "no container mutation happened, so the batch can compensate exactly")
}

func TestRefreshStagedRoutingAfterMutationIsUncertain(t *testing.T) {
	ctx := context.Background()
	errListener := errors.New("listener still serves the old route")
	s := &Scheduler{}
	s.SetRouteRefresher(func(context.Context, string) error { return errListener })

	err := s.refreshStagedRouting(ctx, "routing-server", staging.Plan{RoutingChanged: true}, true)
	require.ErrorIs(t, err, errListener)
	assert.True(t, staging.IsUncertainPublish(err), "a replaced container must not be rolled back under a stale listener")
}
