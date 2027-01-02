// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package runtimeprofile_test

import (
	"testing"

	"carbonmine.dev/panel/internal/integration/runtimeprofile"
	"carbonmine.dev/panel/internal/testkit/runtimecontract"
)

func TestContract(t *testing.T) {
	runtimecontract.RunContract(t, runtimeprofile.DescribeRuntime)
}
