// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package staging

import (
	"context"
	"testing"

	storage "carbonmine.dev/panel/internal/db"
	"github.com/stretchr/testify/require"
)

// TestRecordObservedIdentityPreservesRoutingClaim proves recovery records only
// the container identity it observed. A routing claim made after the recovery
// snapshot was taken must survive that save.
func TestRecordObservedIdentityPreservesRoutingClaim(t *testing.T) {
	ctx := context.Background()
	store, _ := newStageStore(t)
	server := &storage.Server{
		ID: "observed-identity", Name: "Observed Identity", NodeID: "local",
		DataPath: t.TempDir(), ContainerID: "original", Status: storage.StatusStopped,
		ProxyHostname: "old.example.com", ProxyListenerID: "primary",
	}
	require.NoError(t, store.CreateServer(ctx, server))

	claimed, err := store.ClaimServerRouting(ctx, server.ID, "later.example.com", "secondary", "old.example.com", "primary")
	require.NoError(t, err)
	require.NotNil(t, claimed)

	require.NoError(t, recordObservedIdentity(ctx, store, server, "replacement"))

	got, err := store.GetServer(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, "replacement", got.ContainerID)
	require.Equal(t, claimed.ProxyHostname, got.ProxyHostname, "observed identity save clobbered the routing hostname")
	require.Equal(t, claimed.ProxyListenerID, got.ProxyListenerID, "observed identity save clobbered the routing listener")
}
