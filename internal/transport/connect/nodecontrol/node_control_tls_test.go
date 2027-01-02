// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package nodecontrol

import (
	"crypto/tls"
	"os"
	"strings"
	"testing"
)

func TestPrepareNodeControlTLSRejectsMalformedNonemptyCertificate(t *testing.T) {
	cfg := writeNodeControlTestPKI(t)
	if err := os.WriteFile(cfg.ServerCertFile, []byte("not a PEM certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareNodeControlTLS(t.Context(), newTestStore(t), cfg)
	if prepared != nil || err == nil || !strings.Contains(err.Error(), "load node control server certificate") {
		t.Fatalf("expected certificate refusal before constructing the RPC server, got %v", err)
	}
}

func TestPrepareNodeControlTLSRejectsMismatchedSigningKey(t *testing.T) {
	cfg := writeNodeControlTestPKI(t)
	cfg.ClientCAKeyFile = writeNodeControlTestPKI(t).ClientCAKeyFile
	prepared, err := PrepareNodeControlTLS(t.Context(), newTestStore(t), cfg)
	if prepared != nil || err == nil || !strings.Contains(err.Error(), "signing key does not match") {
		t.Fatalf("expected enrollment signing key refusal during preparation, got %v", err)
	}
}

func TestPreparedNodeControlHandlerUsesValidatedCredentials(t *testing.T) {
	cfg := writeNodeControlTestPKI(t)
	store := newTestStore(t)
	prepared, err := PrepareNodeControlTLS(t.Context(), store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{cfg.ServerCertFile, cfg.ServerKeyFile, cfg.ClientCAFile, cfg.ClientCAKeyFile} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	panel := NewListener(Dependencies{Store: store})
	handler, tlsCfg, err := panel.PreparedHandler(prepared)
	if err != nil {
		t.Fatal(err)
	}
	if handler == nil || tlsCfg == nil || tlsCfg.MinVersion != tls.VersionTLS13 || tlsCfg.ClientAuth != tls.VerifyClientCertIfGiven ||
		len(tlsCfg.Certificates) != 1 || tlsCfg.ClientCAs == nil {
		t.Fatal("missing dedicated handler or validated TLS configuration")
	}
}

func TestPreparedNodeControlHandlerRejectsMissingOrForeignPreparation(t *testing.T) {
	panel := NewListener(Dependencies{Store: newTestStore(t)})
	t.Run("missing", func(t *testing.T) {
		for _, prepared := range []*PreparedNodeControlTLS{nil, {}} {
			if handler, tlsCfg, err := panel.PreparedHandler(prepared); err == nil || handler != nil || tlsCfg != nil {
				t.Errorf("attached without validated TLS material (nil input: %t)", prepared == nil)
			}
		}
	})
	t.Run("different store", func(t *testing.T) {
		prepared, err := PrepareNodeControlTLS(t.Context(), newTestStore(t), writeNodeControlTestPKI(t))
		if err != nil {
			t.Fatal(err)
		}
		if handler, tlsCfg, err := panel.PreparedHandler(prepared); err == nil || handler != nil || tlsCfg != nil {
			t.Fatal("attached an authority from another store")
		}
	})
}
