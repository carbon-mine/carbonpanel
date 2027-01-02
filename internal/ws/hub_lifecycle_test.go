// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package ws

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/command"
	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rbac"
	"github.com/gorilla/websocket"
	"gorm.io/gorm"
)

func newStopTestHub() *Hub {
	return &Hub{
		log:        logger.New(),
		clients:    make(map[*Client]bool),
		register:   make(chan *Client),
		unregister: make(chan *Client),
		quit:       make(chan struct{}),
		// Keep the bounded-wait tests fast; production uses the 5s default.
		registerTimeout: 150 * time.Millisecond,
	}
}

// TestSendRegisterDoesNotBlockWithoutRunLoop is the regression test for the hang.
//
// ServeHTTP did `h.register <- client` on an UNBUFFERED channel with no escape.
// If the Run loop was not running - or had exited - that send never completed and
// the HTTP handler goroutine hung forever, leaking a goroutine and an upgraded
// connection on every such request.
func TestSendRegisterDoesNotBlockWithoutRunLoop(t *testing.T) {
	h := newStopTestHub()
	// NOTE: Run() deliberately NOT started.

	client := &Client{hub: h, done: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if h.sendRegister(context.Background(), client) {
			t.Error("a client must not be accepted when no Run loop is consuming")
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("register blocked with no Run loop; ServeHTTP would hang the handler")
	}
}

// TestSendRegisterRespectsCancelledRequestContext covers the third arm of the
// select: a client that disconnects mid-handshake must not be left parked.
func TestSendRegisterRespectsCancelledRequestContext(t *testing.T) {
	h := newStopTestHub() // no Run loop
	client := &Client{hub: h, done: make(chan struct{})}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		if h.sendRegister(ctx, client) {
			t.Error("expected sendRegister to report failure on a cancelled request")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sendRegister ignored request cancellation")
	}
}

// TestSendRegisterReturnsAfterStop covers the other direction: the loop was
// running, then Stop is called. Producers must be released, not stranded.
func TestSendRegisterReturnsAfterStop(t *testing.T) {
	h := newStopTestHub()
	runTestHub(t, h)
	if !h.sendRegister(t.Context(), newUnregisterTestClient(h)) {
		t.Fatal("initial registration failed")
	}
	h.Stop()

	client := &Client{hub: h, done: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if h.sendRegister(context.Background(), client) {
			t.Error("stopped hub accepted a registration")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("register blocked after Stop; producers are stranded")
	}
}

// TestSendUnregisterReturnsAfterStop covers the readPump teardown send, which
// had the identical blocking hazard.
func TestSendUnregisterReturnsAfterStop(t *testing.T) {
	h := newStopTestHub()
	runTestHub(t, h)
	if !h.sendRegister(t.Context(), newUnregisterTestClient(h)) {
		t.Fatal("initial registration failed")
	}
	h.Stop()

	client := &Client{hub: h, done: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.sendUnregister(client)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("unregister blocked after Stop")
	}
}

// TestStopIsIdempotent guards the sync.Once: repeated Stop must not panic on a
// second close of an already-closed channel.
func TestStopIsIdempotent(t *testing.T) {
	h := newStopTestHub()
	runTestHub(t, h)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Stop()
		}()
	}
	wg.Wait()
}

// TestStopClosesConnectedClients verifies Stop actually releases the client
// pumps rather than only closing the quit channel.
func TestStopClosesConnectedClients(t *testing.T) {
	h := newStopTestHub()
	runTestHub(t, h)

	c := &Client{
		hub:  h,
		send: make(chan []byte, 1),
		done: make(chan struct{}),
	}

	select {
	case h.register <- c:
	case <-time.After(5 * time.Second):
		t.Fatal("could not register client")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.clientsMu.RLock()
		_, ok := h.clients[c]
		h.clientsMu.RUnlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client was never registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	h.Stop()

	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not close the client's done channel; pumps would linger")
	}
}

// TestRunReturnsAfterStop asserts the loop itself actually exits.
func TestRunReturnsAfterStop(t *testing.T) {
	h := newStopTestHub()
	exited := runTestHub(t, h)
	h.Stop()
	waitHubEvent(t, exited, "Run after Stop")
}

func newSocketTestHub(t *testing.T) *Hub {
	t.Helper()
	store, err := db.NewSQLiteStore(&config.Config{Database: config.DatabaseConfig{
		Path: filepath.Join(t.TempDir(), "hub.db"), AutoMigrate: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := auth.NewManager(store, nil, &config.AuthConfig{AllowNoAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	return NewHub(nil, manager, nil, store, nil, nil, logger.New())
}

func runTestHub(t *testing.T, h *Hub) <-chan struct{} {
	t.Helper()
	exited := make(chan struct{})
	go func() {
		h.Run()
		close(exited)
	}()
	t.Cleanup(func() {
		h.Stop()
		waitHubEvent(t, exited, "Run to drain")
	})
	return exited
}

func waitHubEvent(t *testing.T, event <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func dialTestHub(t *testing.T, server *httptest.Server) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestHubStopBeforeRunRejectsUpgrade(t *testing.T) {
	h := newSocketTestHub(t)
	h.Stop()
	h.Stop()
	waitHubEvent(t, runTestHub(t, h), "Run after Stop")
	server := httptest.NewServer(h)
	defer server.Close()
	conn, res, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
	if conn != nil {
		_ = conn.Close()
	}
	if res != nil {
		_ = res.Body.Close()
	}
	if err == nil || res == nil || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatal("stopped hub did not refuse the handshake before upgrade with 503")
	}
}

func TestHubStopRacesRegistration(t *testing.T) {
	for range 100 {
		h := newStopTestHub()
		exited := runTestHub(t, h)
		first := newUnregisterTestClient(h)
		if !h.sendRegister(t.Context(), first) {
			t.Fatal("initial registration failed")
		}
		c := newUnregisterTestClient(h)
		accepted := make(chan bool, 1)
		go func() { accepted <- h.sendRegister(t.Context(), c) }()
		h.Stop()
		waitHubEvent(t, exited, "Run after concurrent Stop")
		waitHubEvent(t, first.done, "initial client close")
		if <-accepted {
			select {
			case <-c.done:
			default:
				t.Fatal("handed-off client outlived shutdown")
			}
		}
		if len(h.clients) != 0 {
			t.Fatal("stopped hub retained a client")
		}
	}
}

func TestHubStopJoinsBlockedWriter(t *testing.T) {
	h := newSocketTestHub(t)
	exited := runTestHub(t, h)
	server := httptest.NewUnstartedServer(h)
	gate := &consoleWriteGate{Listener: server.Listener}
	server.Listener = gate
	server.Start()
	defer server.Close()
	conn := dialTestHub(t, server)
	pause := &consoleWritePause{remote: conn.LocalAddr().String(), entered: make(chan struct{}), release: make(chan struct{})}
	gate.pause.Store(pause)
	release := sync.OnceFunc(func() { close(pause.release) })
	defer release()
	ping := mustMarshalMsg(t, &v1.WebSocketClientMessage{Type: v1.WSMessageType_WS_MESSAGE_TYPE_PING})
	if err := conn.WriteMessage(websocket.BinaryMessage, ping); err != nil {
		t.Fatal(err)
	}
	waitHubEvent(t, pause.entered, "blocked pong")
	h.Stop()
	select {
	case <-exited:
		t.Fatal("Run returned with writePump still writing")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	waitHubEvent(t, exited, "writer to exit")
	if len(h.clients) != 0 {
		t.Fatal("stopped hub retained a client")
	}
}

func TestHubStopCancelsCommandAndJoinsReader(t *testing.T) {
	h := newSocketTestHub(t)
	entered, canceled, abort := make(chan struct{}), make(chan struct{}), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.45")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/game/json"):
			close(entered)
			select {
			case <-r.Context().Done():
				close(canceled)
			case <-abort:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	defer close(abort)
	var err error
	h.docker, err = docker.NewClient(api.URL, h.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.docker.Close() })
	exited := runHubCommand(t, h, "", "list")
	waitHubEvent(t, entered, "command inspect")
	// Hold cleanup after cancellation so a loop that joins only the writer
	// cannot pass simply because the reader happened to finish first.
	h.clientsMu.RLock()
	var client *Client
	for client = range h.clients {
		break
	}
	h.clientsMu.RUnlock()
	if client == nil {
		t.Fatal("command running for an untracked client")
	}
	client.subscriptionsMu.Lock()
	unlock := sync.OnceFunc(client.subscriptionsMu.Unlock)
	defer unlock()
	h.Stop()
	waitHubEvent(t, canceled, "inspect cancellation")
	select {
	case <-exited:
		t.Fatal("Run returned before readPump cleanup")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	waitHubEvent(t, exited, "reader to exit")
}

func runHubCommand(t *testing.T, h *Hub, nodeID, text string) <-chan struct{} {
	t.Helper()
	var err error
	h.enforcer, err = rbac.NewEnforcer(h.store.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.enforcer.SeedDefaultPolicies(false); err != nil {
		t.Fatal(err)
	}
	if err := h.store.CreateServer(t.Context(), &db.Server{ID: "s1", Name: "Game", ContainerID: "game", NodeID: nodeID, ModLoader: db.ModLoaderVanilla, MCVersion: "1.21"}); err != nil {
		t.Fatal(err)
	}
	exited := runTestHub(t, h)
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	conn := dialTestHub(t, server)
	msg := mustMarshalMsg(t, &v1.WebSocketClientMessage{
		Type:    v1.WSMessageType_WS_MESSAGE_TYPE_COMMAND,
		Payload: &v1.WebSocketClientMessage_Command{Command: &v1.CommandMessage{ServerId: "s1", Command: text}},
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, msg); err != nil {
		t.Fatal(err)
	}
	return exited
}

func TestHubStopCancelsSenderExecutorLookup(t *testing.T) {
	h := newSocketTestHub(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.45")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/game/json"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"State":{"Status":"running"}}`))
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	cli, err := docker.NewClient(api.URL, h.log)
	if err != nil {
		t.Fatal(err)
	}
	pool := docker.NewClientPool(h.store, cli, h.log)
	t.Cleanup(func() { _ = pool.Close() })
	h.SetPool(pool)
	h.sender = command.NewSender(h.store, nil, cli, pool)
	h.logStreamer = logger.NewLogStreamer(cli.GetDockerClient(), h.log, 10)
	t.Cleanup(h.logStreamer.Close)
	node := &db.Node{ID: "game-node", Name: "game-node", Host: api.URL, IsLocal: true}
	if err := h.store.CreateNode(t.Context(), node); err != nil {
		t.Fatal(err)
	}

	// The hub's status check populates the cache. Block the sender's
	// revalidation of that same node, while the save-on guard is held.
	entered, canceled, abort := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(abort)
	var lookup sync.Once
	if err := h.store.DB().Callback().Query().Before("gorm:query").Register("test:sender_lookup", func(tx *gorm.DB) {
		if tx.Statement.Table != "nodes" || pool.Stats().TotalRequests != 2 {
			return
		}
		lookup.Do(func() {
			close(entered)
			select {
			case <-tx.Statement.Context.Done():
				close(canceled)
			case <-abort:
			}
		})
	}); err != nil {
		t.Fatal(err)
	}
	exited := runHubCommand(t, h, node.ID, "save-on")
	waitHubEvent(t, entered, "sender executor lookup")
	if !docker.ServerTransitionInFlight("s1") {
		t.Fatal("sender lookup started without the save-on guard")
	}
	h.Stop()
	waitHubEvent(t, canceled, "sender executor lookup cancellation")
	waitHubEvent(t, exited, "reader to exit")
	if docker.ServerTransitionInFlight("s1") {
		t.Fatal("save-on guard retained after reader exit")
	}
	logs := h.logStreamer.GetLogs("game", 0)
	if len(logs) != 2 || !logs[0].IsCommand || !logs[1].IsError {
		t.Fatalf("want command and failure logged before reader exit, got %v", logs)
	}
}

func TestHubStopReleasesBlockedControlSend(t *testing.T) {
	c := newUnregisterTestClient(newStopTestHub())
	for len(c.send) < cap(c.send) {
		c.send <- nil
	}
	exited := make(chan struct{})
	go func() {
		c.sendPong()
		close(exited)
	}()
	close(c.done)
	waitHubEvent(t, exited, "full control queue to release")
}

func TestHubStopJoinsHijackedUpgrade(t *testing.T) {
	h := newSocketTestHub(t)
	server := httptest.NewUnstartedServer(h)
	gate := &consoleWriteGate{Listener: server.Listener}
	server.Listener = gate
	pause := &consoleWritePause{entered: make(chan struct{}), release: make(chan struct{})}
	h.SetCheckOrigin(func(r *http.Request) bool {
		pause.remote = r.RemoteAddr
		gate.pause.Store(pause)
		return true
	})
	exited := runTestHub(t, h)
	server.Start()
	defer server.Close()
	release := sync.OnceFunc(func() { close(pause.release) })
	defer release()
	// Pause the 101 response after Hijack but before the registration send.
	dialed := make(chan *websocket.Conn, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() {
		conn, _, _ := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
		dialed <- conn
	}()
	waitHubEvent(t, pause.entered, "hijacked upgrade")
	h.Stop()
	select {
	case <-exited:
		t.Fatal("Run returned with a hijacked upgrade in progress")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	waitHubEvent(t, exited, "rejected upgrade to exit")
	conn := <-dialed
	if conn == nil {
		t.Fatal("expected a completed handshake")
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := conn.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseAbnormalClosure) {
		t.Fatalf("late upgrade was not closed: %v", err)
	}
}
