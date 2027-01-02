// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package proxy

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
)

// Helper to write Minecraft varint
func writeTestVarInt(buf *bytes.Buffer, val int) {
	uval := uint32(val)
	for {
		b := byte(uval & 0x7F)
		uval >>= 7
		if uval != 0 {
			b |= 0x80
		}
		buf.WriteByte(b)
		if uval == 0 {
			break
		}
	}
}

// Helper to build a Minecraft handshake packet
func buildTestHandshakePacket(protocolVersion int, hostname string, port uint16, nextState int) []byte {
	var body bytes.Buffer
	writeTestVarInt(&body, 0x00) // Packet ID: Handshake
	writeTestVarInt(&body, protocolVersion)

	// String: length prefix + utf8
	writeTestVarInt(&body, len(hostname))
	body.WriteString(hostname)

	// Port: 2 bytes big endian
	_ = binary.Write(&body, binary.BigEndian, port)

	// Next state
	writeTestVarInt(&body, nextState)

	var packet bytes.Buffer
	writeTestVarInt(&packet, body.Len())
	packet.Write(body.Bytes())
	return packet.Bytes()
}

// Helper to get a random free port on localhost
func getFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen on free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func newTestDirectKnockManager(wakeHandler WakeHandler, log *logger.Logger) *DirectKnockManager {
	mgr := NewDirectKnockManager(wakeHandler, log)
	mgr.SetKnockBindHost("127.0.0.1")
	mgr.listen = loopbackOnlyDirectKnockListener
	return mgr
}

func loopbackOnlyDirectKnockListener(network, address string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("test direct knock listener refuses non-loopback address %q", host)
	}
	return net.Listen(network, address)
}

func TestKnockListenAddr_DefaultAllInterfaces(t *testing.T) {
	if got := knockListenAddr("", 25565); got != ":25565" {
		t.Fatalf("got %q want :25565", got)
	}
	if got := knockListenAddr("127.0.0.1", 25565); got != "127.0.0.1:25565" {
		t.Fatalf("got %q want 127.0.0.1:25565", got)
	}
}

func TestLoopbackOnlyDirectKnockListenerRejectsWildcard(t *testing.T) {
	for _, address := range []string{"0.0.0.0:25565", "[::]:25565", "192.0.2.10:25565"} {
		t.Run(address, func(t *testing.T) {
			ln, err := loopbackOnlyDirectKnockListener("tcp", address)
			if err == nil {
				_ = ln.Close()
				t.Fatalf("listener accepted non-loopback address %q", address)
			}
		})
	}
}

func TestDirectKnock_StartKnockUsesLoopbackBindAndInjectedListen(t *testing.T) {
	var seenAddr string
	port := getFreePort(t)
	mgr := newTestDirectKnockManager(nil, logger.New())
	mgr.listen = func(network, address string) (net.Listener, error) {
		seenAddr = address
		return loopbackOnlyDirectKnockListener(network, address)
	}
	srv := &db.Server{ID: "bind-host", Name: "bind", Port: port, Status: db.StatusDeepSleep}
	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock: %v", err)
	}
	defer mgr.StopKnock(srv.ID)

	want := fmt.Sprintf("127.0.0.1:%d", port)
	if seenAddr != want {
		t.Fatalf("directKnockListen address = %q, want %q", seenAddr, want)
	}
}

// Test 1: Direct knock listener starts and stops, binding the port
func TestDirectKnock_StartStop(t *testing.T) {
	port := getFreePort(t)
	log := logger.New()
	mgr := newTestDirectKnockManager(nil, log)

	srv := &db.Server{
		ID:     "srv-start-stop",
		Name:   "Test Server",
		Port:   port,
		Status: db.StatusDeepSleep,
	}

	err := mgr.StartKnock(srv)
	if err != nil {
		t.Fatalf("expected StartKnock to succeed: %v", err)
	}

	if !mgr.HasKnock(srv.ID) {
		t.Fatalf("expected HasKnock to return true")
	}

	// Verify port is bound
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("failed to connect to knock listener on port %d: %v", port, err)
	}
	conn.Close()

	// Stop knock
	mgr.StopKnock(srv.ID)
	if mgr.HasKnock(srv.ID) {
		t.Fatalf("expected HasKnock to return false after StopKnock")
	}

	// Wait briefly for OS to release socket
	time.Sleep(50 * time.Millisecond)

	// Verify port is freed
	testLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("expected port %d to be freed after StopKnock: %v", port, err)
	}
	testLn.Close()
}

// Test 2: Direct knock responds with asleep MOTD on SLP ping (NextState=1)
func TestDirectKnock_SLPPing(t *testing.T) {
	port := getFreePort(t)
	log := logger.New()
	mgr := newTestDirectKnockManager(nil, log)

	srv := &db.Server{
		ID:     "srv-slp-ping",
		Name:   "Test Server SLP",
		Port:   port,
		Status: db.StatusDeepSleep,
	}

	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock failed: %v", err)
	}
	defer mgr.StopAll()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("failed to dial knock port: %v", err)
	}
	defer conn.Close()

	// 1. Send Handshake with NextState = 1 (Status)
	handshake := buildTestHandshakePacket(765, "127.0.0.1", uint16(port), 1)
	if _, err := conn.Write(handshake); err != nil {
		t.Fatalf("failed to write handshake: %v", err)
	}

	// 2. Send Status Request (Packet ID 0x00, empty body)
	var req bytes.Buffer
	writeTestVarInt(&req, 1) // length
	writeTestVarInt(&req, 0) // packet id 0
	if _, err := conn.Write(req.Bytes()); err != nil {
		t.Fatalf("failed to write status request: %v", err)
	}

	// 3. Read Status Response
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	respLen, err := ReadVarInt(conn)
	if err != nil {
		t.Fatalf("failed to read response length: %v", err)
	}
	respData := make([]byte, respLen)
	if _, err := io.ReadFull(conn, respData); err != nil {
		t.Fatalf("failed to read response data: %v", err)
	}

	// Packet ID should be 0x00
	reader := bytes.NewReader(respData)
	pktID, err := ReadVarInt(reader)
	if err != nil || pktID != 0 {
		t.Fatalf("expected packet id 0, got %d (err: %v)", pktID, err)
	}

	jsonLen, err := ReadVarInt(reader)
	if err != nil {
		t.Fatalf("failed to read json string length: %v", err)
	}
	jsonBytes := make([]byte, jsonLen)
	if _, err := io.ReadFull(reader, jsonBytes); err != nil {
		t.Fatalf("failed to read json payload: %v", err)
	}

	var payload struct {
		Description struct {
			Text string `json:"text"`
		} `json:"description"`
	}
	if err := json.Unmarshal(jsonBytes, &payload); err != nil {
		t.Fatalf("failed to unmarshal JSON status: %v", err)
	}

	if !strings.Contains(payload.Description.Text, "deep sleep") {
		t.Fatalf("expected MOTD to contain 'deep sleep', got: %s", payload.Description.Text)
	}
}

// Test 3: Direct knock releases port and sends disconnect packet on login intent (NextState=2)
func TestDirectKnock_LoginIntent_ReleasesPortAndDisconnects(t *testing.T) {
	port := getFreePort(t)
	log := logger.New()
	mgr := newTestDirectKnockManager(nil, log)

	srv := &db.Server{
		ID:     "srv-login-intent",
		Name:   "Test Server Login",
		Port:   port,
		Status: db.StatusDeepSleep,
	}

	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock failed: %v", err)
	}
	defer mgr.StopAll()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("failed to dial knock port: %v", err)
	}
	defer conn.Close()

	// Send Handshake with NextState = 2 (Login)
	handshake := buildTestHandshakePacket(765, "127.0.0.1", uint16(port), 2)
	if _, err := conn.Write(handshake); err != nil {
		t.Fatalf("failed to write handshake: %v", err)
	}

	// Read disconnect response
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	respLen, err := ReadVarInt(conn)
	if err != nil {
		t.Fatalf("failed to read disconnect packet length: %v", err)
	}
	respData := make([]byte, respLen)
	if _, err := io.ReadFull(conn, respData); err != nil {
		t.Fatalf("failed to read disconnect payload: %v", err)
	}

	// Packet ID 0x00 for Login Disconnect
	reader := bytes.NewReader(respData)
	pktID, err := ReadVarInt(reader)
	if err != nil || pktID != 0 {
		t.Fatalf("expected packet id 0, got %d", pktID)
	}
	msgLen, err := ReadVarInt(reader)
	if err != nil {
		t.Fatalf("failed to read disconnect message length: %v", err)
	}
	msgBytes := make([]byte, msgLen)
	if _, err := io.ReadFull(reader, msgBytes); err != nil {
		t.Fatalf("failed to read disconnect message: %v", err)
	}
	msg := string(msgBytes)
	if !strings.Contains(msg, "Carbon") || !strings.Contains(msg, "deep sleep") {
		t.Fatalf("expected disconnect message to mention Carbon and deep sleep, got: %s", msg)
	}

	// Verify listener is closed immediately so port is free
	time.Sleep(50 * time.Millisecond)
	if mgr.HasKnock(srv.ID) {
		t.Fatalf("expected knock listener to be stopped after login intent")
	}

	testLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("expected port to be free for Docker to bind: %v", err)
	}
	testLn.Close()
}

// Test 4: Direct knock triggers wake handler on login intent
func TestDirectKnock_LoginIntent_TriggersWakeHandler(t *testing.T) {
	port := getFreePort(t)
	log := logger.New()

	var woke atomic.Bool
	var wokeServerID string
	var mu sync.Mutex

	wakeHandler := func(ctx context.Context, serverID string) error {
		mu.Lock()
		wokeServerID = serverID
		mu.Unlock()
		woke.Store(true)
		return nil
	}

	mgr := newTestDirectKnockManager(wakeHandler, log)

	srv := &db.Server{
		ID:     "srv-wake-handler-test",
		Name:   "Test Wake Server",
		Port:   port,
		Status: db.StatusDeepSleep,
	}

	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock failed: %v", err)
	}
	defer mgr.StopAll()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("failed to dial: %v", err)
	}
	defer conn.Close()

	handshake := buildTestHandshakePacket(765, "127.0.0.1", uint16(port), 2)
	if _, err := conn.Write(handshake); err != nil {
		t.Fatalf("failed to write handshake: %v", err)
	}

	// Wait up to 1 second for wakeHandler to be called
	deadline := time.Now().Add(time.Second)
	for !woke.Load() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	if !woke.Load() {
		t.Fatalf("expected wakeHandler to be called on login intent")
	}

	mu.Lock()
	defer mu.Unlock()
	if wokeServerID != srv.ID {
		t.Fatalf("expected wakeHandler to be called with %s, got %s", srv.ID, wokeServerID)
	}
}

// Test 5: StopAll cleanly closes multiple listeners
func TestDirectKnock_StopAll(t *testing.T) {
	port1 := getFreePort(t)
	port2 := getFreePort(t)
	log := logger.New()
	mgr := newTestDirectKnockManager(nil, log)

	_ = mgr.StartKnock(&db.Server{ID: "srv-1", Port: port1, Status: db.StatusDeepSleep})
	_ = mgr.StartKnock(&db.Server{ID: "srv-2", Port: port2, Status: db.StatusDeepSleep})

	if !mgr.HasKnock("srv-1") || !mgr.HasKnock("srv-2") {
		t.Fatalf("expected both knock listeners to be active")
	}

	mgr.StopAll()

	if mgr.HasKnock("srv-1") || mgr.HasKnock("srv-2") {
		t.Fatalf("expected all knock listeners to be stopped")
	}
}

// Test 6: Direct knock completes full SLP Ping and Pong round-trip without early RST
func TestDirectKnock_SLPPingAndPongRoundTrip(t *testing.T) {
	port := getFreePort(t)
	log := logger.New()
	mgr := newTestDirectKnockManager(nil, log)

	srv := &db.Server{
		ID:     "srv-slp-pingpong",
		Name:   "Test Server SLP PingPong",
		Port:   port,
		Status: db.StatusDeepSleep,
	}

	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock failed: %v", err)
	}
	defer mgr.StopAll()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("failed to dial knock port: %v", err)
	}
	defer conn.Close()

	// 1. Handshake (NextState = 1)
	handshake := buildTestHandshakePacket(765, "127.0.0.1", uint16(port), 1)
	if _, err := conn.Write(handshake); err != nil {
		t.Fatalf("failed to write handshake: %v", err)
	}

	// 2. Status Request (ID 0x00)
	var req bytes.Buffer
	writeTestVarInt(&req, 1)
	writeTestVarInt(&req, 0)
	if _, err := conn.Write(req.Bytes()); err != nil {
		t.Fatalf("failed to write status request: %v", err)
	}

	// 3. Status Response
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	respLen, err := ReadVarInt(conn)
	if err != nil {
		t.Fatalf("failed to read status response length: %v", err)
	}
	respData := make([]byte, respLen)
	if _, err := io.ReadFull(conn, respData); err != nil {
		t.Fatalf("failed to read status response data: %v", err)
	}

	// 4. Ping Request (ID 0x01 + 8-byte payload)
	var pingReq bytes.Buffer
	writeTestVarInt(&pingReq, 9) // 1 byte ID + 8 bytes payload
	writeTestVarInt(&pingReq, 1) // ID 0x01
	pingPayload := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	pingReq.Write(pingPayload)
	if _, err := conn.Write(pingReq.Bytes()); err != nil {
		t.Fatalf("failed to write ping request: %v", err)
	}

	// 5. Pong Response (ID 0x01 + 8-byte payload)
	pongLen, err := ReadVarInt(conn)
	if err != nil {
		t.Fatalf("failed to read pong packet length: %v", err)
	}
	pongData := make([]byte, pongLen)
	if _, err := io.ReadFull(conn, pongData); err != nil {
		t.Fatalf("failed to read pong data: %v", err)
	}
	if len(pongData) != 9 || pongData[0] != 0x01 {
		t.Fatalf("expected pong packet id 1 with 8 bytes, got %v", pongData)
	}
	if !bytes.Equal(pongData[1:], pingPayload) {
		t.Fatalf("pong payload mismatch: got %v, want %v", pongData[1:], pingPayload)
	}
}

// Test 7: Direct knock handles Login intent when client immediately sends Login Start packet
func TestDirectKnock_LoginIntentWithLoginStartPacket(t *testing.T) {
	port := getFreePort(t)
	log := logger.New()
	mgr := newTestDirectKnockManager(nil, log)

	srv := &db.Server{
		ID:     "srv-login-start-test",
		Name:   "Test Server Login Start",
		Port:   port,
		Status: db.StatusDeepSleep,
	}

	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock failed: %v", err)
	}
	defer mgr.StopAll()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("failed to dial knock port: %v", err)
	}
	defer conn.Close()

	// 1. Send Handshake with NextState = 2 (Login)
	handshake := buildTestHandshakePacket(765, "127.0.0.1", uint16(port), 2)
	if _, err := conn.Write(handshake); err != nil {
		t.Fatalf("failed to write handshake: %v", err)
	}

	// 2. Immediately send Login Start packet (Packet ID 0x00, String 'Steve')
	var loginStart bytes.Buffer
	var loginInner bytes.Buffer
	writeTestVarInt(&loginInner, 0) // Packet ID 0x00 (Login Start)
	username := "Steve"
	writeTestVarInt(&loginInner, len(username))
	loginInner.WriteString(username)
	writeTestVarInt(&loginStart, loginInner.Len())
	loginStart.Write(loginInner.Bytes())

	if _, err := conn.Write(loginStart.Bytes()); err != nil {
		t.Fatalf("failed to write login start: %v", err)
	}

	// 3. Read disconnect response
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	respLen, err := ReadVarInt(conn)
	if err != nil {
		t.Fatalf("failed to read disconnect packet length: %v", err)
	}
	respData := make([]byte, respLen)
	if _, err := io.ReadFull(conn, respData); err != nil {
		t.Fatalf("failed to read disconnect payload: %v", err)
	}

	reader := bytes.NewReader(respData)
	pktID, err := ReadVarInt(reader)
	if err != nil || pktID != 0 {
		t.Fatalf("expected packet id 0, got %d", pktID)
	}
	msgLen, err := ReadVarInt(reader)
	if err != nil {
		t.Fatalf("failed to read disconnect message length: %v", err)
	}
	msgBytes := make([]byte, msgLen)
	if _, err := io.ReadFull(reader, msgBytes); err != nil {
		t.Fatalf("failed to read disconnect message: %v", err)
	}
	msg := string(msgBytes)
	if !strings.Contains(msg, "Carbon") || !strings.Contains(msg, "deep sleep") {
		t.Fatalf("expected disconnect message to mention Carbon and deep sleep, got: %s", msg)
	}
}

func TestDirectKnock_TransferIntent_Wakes(t *testing.T) {
	port := getFreePort(t)
	var woke atomic.Bool
	mgr := newTestDirectKnockManager(func(ctx context.Context, serverID string) error {
		if serverID == "srv-transfer" {
			woke.Store(true)
		}
		return nil
	}, logger.New())
	srv := &db.Server{ID: "srv-transfer", Name: "Transfer", Port: port, Status: db.StatusDeepSleep}
	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock failed: %v", err)
	}
	defer mgr.StopAll()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(buildTestHandshakePacket(767, "127.0.0.1", uint16(port), 3)); err != nil {
		t.Fatalf("write: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !woke.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if !woke.Load() {
		t.Fatal("transfer handshake must wake a direct-knock server")
	}
}

func TestDirectKnock_TransferRejectedWhenDisabled(t *testing.T) {
	port := getFreePort(t)
	var woke atomic.Bool
	mgr := newTestDirectKnockManager(func(ctx context.Context, serverID string) error {
		woke.Store(true)
		return nil
	}, logger.New())
	mgr.SetAcceptsTransfers(false)
	srv := &db.Server{ID: "srv-transfer-off", Name: "TransferOff", Port: port, Status: db.StatusDeepSleep}
	if err := mgr.StartKnock(srv); err != nil {
		t.Fatalf("StartKnock failed: %v", err)
	}
	defer mgr.StopAll()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(buildTestHandshakePacket(767, "127.0.0.1", uint16(port), 3)); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	respLen, err := ReadVarInt(conn)
	if err != nil {
		t.Fatalf("read length: %v", err)
	}
	respData := make([]byte, respLen)
	if _, err := io.ReadFull(conn, respData); err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !strings.Contains(string(respData), "not accepted") {
		t.Fatalf("expected transfer rejection, got %q", respData)
	}
	time.Sleep(150 * time.Millisecond)
	if woke.Load() {
		t.Fatal("disabled transfers must not wake")
	}
	if !mgr.HasKnock(srv.ID) {
		t.Fatal("rejected transfer must leave the knock listener up")
	}
}
