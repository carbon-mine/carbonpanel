// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package db

import (
	"reflect"
	"testing"
)

func TestMergeMaps_EdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		base    map[string]any
		overlay map[string]any
		want    map[string]any
	}{
		{
			name:    "both nil",
			base:    nil,
			overlay: nil,
			want:    map[string]any{},
		},
		{
			name:    "empty base",
			base:    map[string]any{},
			overlay: map[string]any{"a": 1},
			want:    map[string]any{"a": 1},
		},
		{
			name:    "empty overlay",
			base:    map[string]any{"a": 1},
			overlay: map[string]any{},
			want:    map[string]any{"a": 1},
		},
		{
			name:    "overlay overrides base",
			base:    map[string]any{"a": 1, "b": "old"},
			overlay: map[string]any{"b": "new", "c": true},
			want:    map[string]any{"a": 1, "b": "new", "c": true},
		},
		{
			name:    "explicit nil clears value",
			base:    map[string]any{"a": 1},
			overlay: map[string]any{"a": nil},
			want:    map[string]any{"a": nil},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeMaps(tc.base, tc.overlay)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("MergeMaps(%v, %v) = %v, want %v", tc.base, tc.overlay, got, tc.want)
			}
		})
	}
}
