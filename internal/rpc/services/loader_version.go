// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	storage "carbonmine.dev/panel/internal/db"
)

// loaderPinForUpdate resolves the pin an immediate write must store. A supplied
// value is validated against the destination loader. When the loader family
// changes and the caller omits loader_version, the old family's pin is cleared
// instead of being carried forward; when the loader is unchanged, an omitted
// pin preserves the stored value. The clear is deterministic and needs no new
// request field, so callers that do not change the loader keep the historical
// omitted-value behavior. A pin is bound to the loader family that produced it:
// silently reusing it would select an invalid or unintended build on the
// destination. The staged path resolves the batch's effective loader instead
// (see internal/db/staged_runtime.go).
func loaderPinForUpdate(currentLoader storage.ModLoader, currentPin string, destination storage.ModLoader, requested *string) (string, error) {
	if requested != nil {
		return storage.ValidateLoaderVersion(destination, *requested)
	}
	if destination != currentLoader {
		return "", nil
	}
	return currentPin, nil
}

// validateLoaderVersion is the immediate-path spelling of the shared pin rule.
func validateLoaderVersion(loader storage.ModLoader, raw string) (string, error) {
	return storage.ValidateLoaderVersion(loader, raw)
}
