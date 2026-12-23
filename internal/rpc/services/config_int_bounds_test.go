// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"math"
	"strconv"
	"strings"
	"testing"
)

func TestApplyConfigUpdatesIntegerBounds(t *testing.T) {
	type sampleConfig struct {
		IntField      int    `json:"intField"`
		Int32Field    int32  `json:"int32Field"`
		Int32PtrField *int32 `json:"int32PtrField"`
		Int64Field    int64  `json:"int64Field"`
	}

	t.Run("valid boundary values", func(t *testing.T) {
		cfg := &sampleConfig{}
		err := applyConfigUpdates(cfg, map[string]string{
			"intField":      strconv.Itoa(math.MaxInt),
			"int32Field":    strconv.Itoa(math.MaxInt32),
			"int32PtrField": strconv.Itoa(math.MinInt32),
			"int64Field":    strconv.FormatInt(math.MinInt64, 10),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.IntField != math.MaxInt {
			t.Fatalf("IntField = %d, want %d", cfg.IntField, math.MaxInt)
		}
		if cfg.Int32Field != math.MaxInt32 {
			t.Fatalf("Int32Field = %d, want %d", cfg.Int32Field, math.MaxInt32)
		}
		if cfg.Int32PtrField == nil || *cfg.Int32PtrField != math.MinInt32 {
			t.Fatalf("Int32PtrField = %v, want %d", cfg.Int32PtrField, math.MinInt32)
		}
		if cfg.Int64Field != math.MinInt64 {
			t.Fatalf("Int64Field = %d, want %d", cfg.Int64Field, math.MinInt64)
		}
	})

	tests := []struct {
		name string
		key  string
		val  string
	}{
		{
			name: "int32 overflow",
			key:  "int32Field",
			val:  strconv.FormatInt(int64(math.MaxInt32)+1, 10),
		},
		{
			name: "int32 underflow",
			key:  "int32Field",
			val:  strconv.FormatInt(int64(math.MinInt32)-1, 10),
		},
		{
			name: "int32 pointer overflow",
			key:  "int32PtrField",
			val:  "9999999999999999999",
		},
		{
			name: "int overflow",
			key:  "intField",
			val:  "99999999999999999999999999",
		},
		{
			name: "int64 overflow",
			key:  "int64Field",
			val:  "9223372036854775808",
		},
		{
			name: "non-numeric",
			key:  "int32Field",
			val:  "not-an-int",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &sampleConfig{}
			err := applyConfigUpdates(cfg, map[string]string{tc.key: tc.val})
			if err == nil {
				t.Fatalf("expected error for %s=%q, got nil", tc.key, tc.val)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("expected error to mention %q, got %v", tc.key, err)
			}
		})
	}
}
