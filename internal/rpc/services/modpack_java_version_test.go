// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"math"
	"strconv"
	"testing"
)

func TestParseJavaVersionInt32(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want int32
	}{
		{name: "empty", raw: "", want: 0},
		{name: "non-numeric", raw: "java21", want: 0},
		{name: "typical java 17", raw: "17", want: 17},
		{name: "typical java 21", raw: "21", want: 21},
		{name: "max int32", raw: strconv.Itoa(math.MaxInt32), want: math.MaxInt32},
		{name: "min int32", raw: strconv.Itoa(math.MinInt32), want: math.MinInt32},
		{name: "int32 overflow", raw: strconv.FormatInt(int64(math.MaxInt32)+1, 10), want: 0},
		{name: "int32 underflow", raw: strconv.FormatInt(int64(math.MinInt32)-1, 10), want: 0},
		{name: "huge overflow", raw: "999999999999999999999", want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseJavaVersionInt32(tc.raw)
			if got != tc.want {
				t.Fatalf("parseJavaVersionInt32(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}
}
