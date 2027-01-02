// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package proxy

import (
	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/platform/logger"
	"testing"
)

func TestUnstartedManagerDefersSubscription(t *testing.T) {
	var cfg config.Config
	cfg.Proxy.ValkeyURL = "invalid://fixture"
	log := logger.New()
	defer func() { _ = log.Close() }()
	inspector := &mockDockerClient{}
	m := NewUnstartedManager(nil, &cfg, log, inspector)
	if m.valkeySync != nil || m.config != &cfg.Proxy || cfg.Proxy.ValkeyURL != "invalid://fixture" || m.dockerClient != inspector {
		t.Fatal("construction must retain live settings and inspector without starting sync")
	}
}
