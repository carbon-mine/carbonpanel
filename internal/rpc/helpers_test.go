// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"testing"
)

func TestIsPollingProcedure(t *testing.T) {
	s := &Server{}
	for _, p := range pollingProcedures {
		if !s.isPollingProcedure(p) {
			t.Errorf("polling procedure %q not recognized", p)
		}
	}
	if s.isPollingProcedure("/carbonpanel.v1.ServerService/DeleteServer") {
		t.Error("mutating procedure classified as polling")
	}
	if s.isPollingProcedure("") {
		t.Error("empty procedure classified as polling")
	}
}
