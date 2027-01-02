// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	conn "carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/noderuntime/enroll"
	"carbonmine.dev/panel/internal/rbac"
	"connectrpc.com/connect"
)

func writeNodeControlAdapterTestPKI(t *testing.T) config.NodeControlConfig {
	t.Helper()
	dir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	writePEM := func(name, blockType string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "adapter-test-node-ca"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caKeyDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCertFile := writePEM("ca.crt", "CERTIFICATE", caDER)
	caKeyFile := writePEM("ca.key", "PRIVATE KEY", caKeyDER)

	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:    []string{"localhost"},
		NotBefore:   now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, serverTemplate, &serverKey.PublicKey, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}

	return config.NodeControlConfig{
		Enabled:         true,
		ListenAddr:      "127.0.0.1:0",
		ServerCertFile:  writePEM("server.crt", "CERTIFICATE", serverDER),
		ServerKeyFile:   writePEM("server.key", "PRIVATE KEY", serverKeyDER),
		ClientCAFile:    caCertFile,
		ClientCAKeyFile: caKeyFile,
		Topology:        "direct_tls",
	}
}

func TestNodeControlAdapterPreparedHandlerOperatorEnrollment(t *testing.T) {
	ctx := t.Context()
	const nodeID = "managed-adapter-node"
	const otherNodeID = "managed-adapter-other"
	const password = "NodeControlAdapter1!"

	store := newTestStore(t)
	if err := store.CreateNode(ctx, &storage.Node{
		ID: nodeID, Name: "Managed Adapter Node", Host: "agent://" + nodeID,
		EndpointGeneration: 2, Enabled: true, Status: storage.NodeStatusOffline,
	}); err != nil {
		t.Fatal(err)
	}
	enforcer, err := rbac.NewEnforcer(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := enforcer.SeedDefaultPolicies(false); err != nil {
		t.Fatal(err)
	}
	if err := enforcer.SetPermissionsForRole("user", []rbac.Permission{
		{Resource: rbac.ResourceNodes, Action: rbac.ActionCreate, ObjectID: nodeID},
		{Resource: rbac.ResourceNodes, Action: rbac.ActionUpdate, ObjectID: nodeID},
	}); err != nil {
		t.Fatal(err)
	}
	manager, err := auth.NewManager(store, enforcer, &config.AuthConfig{
		Local: config.LocalConfig{Enabled: true}, AnonymousAccess: true, SessionTimeout: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := manager.CreateLocalUser(ctx, "adapter-operator", "", password)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AssignRole(ctx, operator.ID, "user", "local"); err != nil {
		t.Fatal(err)
	}
	_, _, token, _, err := manager.Login(ctx, operator.Username, password)
	if err != nil {
		t.Fatal(err)
	}

	pki := writeNodeControlAdapterTestPKI(t)
	prepared, err := PrepareNodeControlTLS(ctx, store, pki)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{store: store, authManager: manager, enforcer: enforcer}
	handler, tlsConfig, err := server.PreparedNodeControlHandler(prepared)
	if err != nil {
		t.Fatalf("PreparedNodeControlHandler failed: %v", err)
	}
	if handler == nil || tlsConfig == nil || tlsConfig.MinVersion != tls.VersionTLS13 ||
		tlsConfig.ClientAuth != tls.VerifyClientCertIfGiven || len(tlsConfig.Certificates) != 1 || tlsConfig.ClientCAs == nil {
		t.Fatal("adapter did not attach the prepared TLS 1.3 node control handler")
	}

	foreignCfg := &config.Config{Database: config.DatabaseConfig{
		Path: filepath.Join(t.TempDir(), "foreign.db"), AutoMigrate: true,
	}}
	foreignStore, err := storage.NewSQLiteStore(foreignCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreignStore.Close() })
	foreignServer := &Server{store: foreignStore, authManager: manager, enforcer: enforcer}
	if foreignHandler, foreignTLS, err := foreignServer.PreparedNodeControlHandler(prepared); err == nil || foreignHandler != nil || foreignTLS != nil {
		t.Fatal("adapter attached node control authority prepared for a foreign store")
	}

	plainRecorder := httptest.NewRecorder()
	handler.ServeHTTP(plainRecorder, httptest.NewRequest(http.MethodPost, conn.NodeControlServiceCreateEnrollmentProcedure, nil))
	if plainRecorder.Code != http.StatusForbidden {
		t.Fatalf("plain HTTP node control request returned %d, want 403", plainRecorder.Code)
	}

	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = tlsConfig
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	serverPEM, err := os.ReadFile(pki.ServerCertFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(serverPEM) {
		t.Fatal("failed to trust test node control serving certificate")
	}
	client := conn.NewNodeControlServiceClient(&http.Client{
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13},
			ForceAttemptHTTP2: true,
		},
	}, srv.URL)

	bundle, createMsg, err := enroll.GenerateNodeBundle(t.TempDir(), nodeID, "Managed Adapter Node")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateEnrollment(ctx, connect.NewRequest(createMsg)); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("unauthenticated CreateEnrollment returned %v, want Unauthenticated", err)
	}
	foreignCreate := connect.NewRequest(&v1.CreateEnrollmentRequest{NodeId: otherNodeID})
	foreignCreate.Header().Set("Authorization", "Bearer "+token)
	if _, err := client.CreateEnrollment(ctx, foreignCreate); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("CreateEnrollment for an ungranted node returned %v, want PermissionDenied", err)
	}
	createReq := connect.NewRequest(createMsg)
	createReq.Header().Set("Authorization", "Bearer "+token)
	created, err := client.CreateEnrollment(ctx, createReq)
	if err != nil {
		t.Fatalf("authorized CreateEnrollment failed: %v", err)
	}
	enrollmentID := created.Msg.GetEnrollment().GetEnrollmentId()
	if enrollmentID == "" {
		t.Fatal("authorized CreateEnrollment returned no enrollment ID")
	}

	deniedChallenge := connect.NewRequest(&v1.BeginEnrollmentChallengeRequest{EnrollmentId: enrollmentID})
	deniedChallenge.Header().Set("Authorization", "Bearer "+token)
	if _, err := client.BeginEnrollmentChallenge(ctx, deniedChallenge); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("BeginEnrollmentChallenge with operator credentials returned %v, want PermissionDenied", err)
	}
	challenge, err := client.BeginEnrollmentChallenge(ctx, connect.NewRequest(&v1.BeginEnrollmentChallengeRequest{EnrollmentId: enrollmentID}))
	if err != nil {
		t.Fatalf("BeginEnrollmentChallenge failed: %v", err)
	}
	claimMsg, err := bundle.BuildClaim(enrollmentID, challenge.Msg, createMsg.GetRequiredCapabilities())
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := client.ClaimEnrollment(ctx, connect.NewRequest(claimMsg))
	if err != nil {
		t.Fatalf("ClaimEnrollment failed: %v", err)
	}
	if claimed.Msg.GetIdentity().GetNodeId() != nodeID {
		t.Fatalf("ClaimEnrollment returned node %q, want %q", claimed.Msg.GetIdentity().GetNodeId(), nodeID)
	}

	if _, err := client.RevokeCredential(ctx, connect.NewRequest(&v1.RevokeCredentialRequest{
		NodeId: nodeID, ConfirmationPhrase: "REVOKE " + nodeID,
	})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("unauthenticated RevokeCredential returned %v, want Unauthenticated", err)
	}
	foreignRevoke := connect.NewRequest(&v1.RevokeCredentialRequest{
		NodeId: otherNodeID, ConfirmationPhrase: "REVOKE " + otherNodeID,
	})
	foreignRevoke.Header().Set("Authorization", "Bearer "+token)
	if _, err := client.RevokeCredential(ctx, foreignRevoke); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("RevokeCredential for an ungranted node returned %v, want PermissionDenied", err)
	}
	revokeReq := connect.NewRequest(&v1.RevokeCredentialRequest{
		NodeId: nodeID, ConfirmationPhrase: "REVOKE " + nodeID,
	})
	revokeReq.Header().Set("Authorization", "Bearer "+token)
	revoked, err := client.RevokeCredential(ctx, revokeReq)
	if err != nil {
		t.Fatalf("authorized RevokeCredential failed: %v", err)
	}
	if revoked.Msg.GetState() != v1.NodeEnrollmentState_NODE_ENROLLMENT_STATE_REVOKED {
		t.Fatalf("authorized RevokeCredential state = %v, want revoked", revoked.Msg.GetState())
	}
}
