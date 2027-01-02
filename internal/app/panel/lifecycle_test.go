// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package panel

import (
	"context"
	"slices"
	"testing"
)

func TestPartialStartupJoinsBeforeReleasingOwners(t *testing.T) {
	var life lifecycle
	var order []string
	life.deferClose(func() { order = append(order, "store") })
	joined := make(chan struct{})
	life.deferClose(func() {
		select {
		case <-joined:
		default:
			t.Error("pool closed while worker was still running")
		}
		order = append(order, "pool")
	})
	life.worker(t.Context(), func(ctx context.Context) {
		<-ctx.Done()
		close(joined)
	})
	life.close()
	life.close()
	select {
	case <-joined:
	default:
		t.Fatal("cleanup returned with a live worker")
	}
	if !slices.Equal(order, []string{"pool", "store"}) {
		t.Fatalf("close order: %v", order)
	}
}
