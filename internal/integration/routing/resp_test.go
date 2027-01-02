// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package routing

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestRESP_FormatAndParse(t *testing.T) {
	cmd := formatRESPCommand("SET", "foo", "bar")
	expected := "*3\r\n$3\r\nSET\r\n$3\r\nfoo\r\n$3\r\nbar\r\n"
	if cmd != expected {
		t.Fatalf("expected %q, got %q", expected, cmd)
	}

	reader := bufio.NewReader(strings.NewReader(expected))
	val, err := parseRESP(reader)
	if err != nil {
		t.Fatalf("failed to parse RESP: %v", err)
	}

	arr, ok := val.([]any)
	if !ok || len(arr) != 3 {
		t.Fatalf("expected array of 3 items, got %v", val)
	}
	if arr[0] != "SET" || arr[1] != "foo" || arr[2] != "bar" {
		t.Fatalf("unexpected items: %v", arr)
	}
}

func TestRESPTruncatedBulkReply(t *testing.T) {
	// An interruption after the payload but before its terminator is not success.
	if _, err := parseRESP(bufio.NewReader(strings.NewReader("$3\r\nfoo"))); !errors.Is(err, io.EOF) {
		t.Fatalf("truncated reply = %v, want EOF", err)
	}
}

func loopbackRESP(t *testing.T, password ...string) (*RespClient, *net.TCPListener) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	client := NewRespClient(listener.Addr().String(), password...)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = client.Close()
	})
	return client, listener
}

// Consume the actual command before stalling the peer. Cleanup also releases
// blocked calls if the interruption under test fails.
func acceptRESP(t *testing.T, listener *net.TCPListener, args ...string) net.Conn {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	want := formatRESPCommand(args...)
	got := make([]byte, len(want))
	if _, err := io.ReadFull(peer, got); err != nil || string(got) != want {
		t.Fatalf("command = %q, %v; want %q", got, err, want)
	}
	return peer
}

func requireRESPClosed(t *testing.T, peer net.Conn) {
	t.Helper()
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("peer read = %v, want EOF", err)
	}
}

func startRESPCall(call func() error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- call() }()
	return result
}

func checkRESPCall(t *testing.T, result <-chan error, want error) {
	t.Helper()
	select {
	case err := <-result:
		if !errors.Is(err, want) {
			t.Fatalf("RESP call = %v, want %v", err, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RESP call still blocked")
	}
}

func TestRespClientCloseInterruptsRouteBroadcast(t *testing.T) {
	client, listener := loopbackRESP(t)
	result := startRESPCall(func() error { return client.DeleteRoute(t.Context(), "play.example") })
	peer := acceptRESP(t, listener, "DEL", ValkeyRouteKeyPrefix+"play.example")

	checkRESPCall(t, startRESPCall(client.Close), nil)
	checkRESPCall(t, result, context.Canceled)
	requireRESPClosed(t, peer)
	// BroadcastRouteRemove still publishes after a failed DEL. Do not redial.
	checkRESPCall(t, startRESPCall(func() error {
		return client.Publish(t.Context(), ValkeyChannelRoutingEvents, "removed")
	}), net.ErrClosed)
	checkRESPCall(t, startRESPCall(client.Close), nil)
}

func TestRespClientCancelStalledCommand(t *testing.T) {
	client, listener := loopbackRESP(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := startRESPCall(func() error { return client.Publish(ctx, "events", "update") })
	peer := acceptRESP(t, listener, "PUBLISH", "events", "update")
	cancel()
	checkRESPCall(t, result, context.Canceled)
	requireRESPClosed(t, peer)

	// A late reply must not be mistaken for the next command's response.
	result = startRESPCall(func() error { return client.Ping(t.Context()) })
	peer = acceptRESP(t, listener, "PING")
	if _, err := io.WriteString(peer, "+PONG\r\n"); err != nil {
		t.Fatal(err)
	}
	checkRESPCall(t, result, nil)
	checkRESPCall(t, startRESPCall(client.Close), nil)
	requireRESPClosed(t, peer)
}

func TestRespClientCommandBudget(t *testing.T) {
	for _, stall := range []string{"write", "reply"} {
		t.Run(stall, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := NewRespClient("")
				conn, peer := net.Pipe()
				defer func() { _ = peer.Close() }()
				client.conn = &respConn{Conn: conn, reader: bufio.NewReader(conn)}
				defer func() { _ = client.Close() }()
				start := time.Now()
				result := startRESPCall(func() error { return client.Ping(context.Background()) })
				if stall == "reply" {
					if _, err := parseRESP(bufio.NewReader(peer)); err != nil {
						t.Fatal(err)
					}
				}
				// Queue a shorter-lived call behind the stalled exchange.
				synctest.Wait()
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				checkRESPCall(t, startRESPCall(func() error { return client.Ping(ctx) }), context.DeadlineExceeded)
				if err := <-result; !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 5*time.Second {
					t.Fatalf("stalled %s: %v after %v, want timeout after 5s", stall, err, time.Since(start))
				}
			})
		})
	}
}

func TestRespClientCloseInterruptsSubscriptionAuth(t *testing.T) {
	client, listener := loopbackRESP(t, "fixture")
	result := startRESPCall(func() error { return client.Subscribe(t.Context(), "events", func(string, string) {}) })
	peer := acceptRESP(t, listener, "AUTH", "fixture")
	checkRESPCall(t, startRESPCall(client.Close), nil)
	checkRESPCall(t, result, context.Canceled)
	requireRESPClosed(t, peer)
}

func TestRespClientSubscriptionRequiresAcknowledgement(t *testing.T) {
	for name, reply := range map[string]string{
		"refused": "-ERR unavailable\r\n",
		"foreign": "*3\r\n+subscribe\r\n+other\r\n:1\r\n",
		"invalid": "*3\r\n+subscribe\r\n+events\r\n:0\r\n",
		"stalled": "",
	} {
		t.Run(name, func(t *testing.T) {
			client, listener := loopbackRESP(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			result := startRESPCall(func() error { return client.Subscribe(ctx, "events", func(string, string) {}) })
			peer := acceptRESP(t, listener, "SUBSCRIBE", "events")
			if reply != "" {
				if _, err := io.WriteString(peer, reply); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-result:
				if err == nil {
					t.Fatal("subscription reported success without a valid acknowledgement")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("subscription setup failed to return")
			}
			requireRESPClosed(t, peer)
		})
	}
}

func TestRespClientSubscriptionShutdown(t *testing.T) {
	client, listener := loopbackRESP(t)
	subscribe := func(ctx context.Context, hold <-chan struct{}) net.Conn {
		message := make(chan string, 1)
		result := startRESPCall(func() error {
			return client.Subscribe(ctx, "events", func(_, msg string) {
				message <- msg
				if hold != nil {
					<-hold
				}
			})
		})
		peer := acceptRESP(t, listener, "SUBSCRIBE", "events")
		ack := "*3\r\n+subscribe\r\n+events\r\n:1\r\n"
		if _, err := io.WriteString(peer, ack+formatRESPCommand("message", "events", "update")); err != nil {
			t.Fatal(err)
		}
		checkRESPCall(t, result, nil)
		select {
		case msg := <-message:
			if msg != "update" {
				t.Fatalf("message = %q", msg)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("missing subscription message")
		}
		return peer
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := subscribe(ctx, nil)
	release := make(chan struct{}, 1)
	defer close(release)
	second := subscribe(t.Context(), release)
	cancel()
	requireRESPClosed(t, first)

	// Close must interrupt even a callback's socket, then join the callback.
	closing := startRESPCall(client.Close)
	requireRESPClosed(t, second)
	select {
	case err := <-closing:
		t.Fatalf("Close returned before callback completed: %v", err)
	default:
	}
	release <- struct{}{}
	checkRESPCall(t, closing, nil)
}
