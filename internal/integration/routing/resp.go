// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package routing

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	respTimeout = 5 * time.Second

	// ValkeyChannelRoutingEvents is the pub/sub channel for route broadcasts.
	ValkeyChannelRoutingEvents = "carbon-panel:routing:events"
	// ValkeyRouteKeyPrefix is the key prefix for stored routes.
	ValkeyRouteKeyPrefix = "carbon-panel:routes:"
)

// RouteInfo holds stored route details in Valkey / Dragonfly KV.
type RouteInfo struct {
	ServerID    string `json:"server_id"`
	Hostname    string `json:"hostname"`
	BackendHost string `json:"backend_host"`
	BackendPort int    `json:"backend_port"`
	ProxyPort   int    `json:"proxy_port"`
	UpdatedAt   int64  `json:"updated_at"`
}

// ValkeyClient is the Valkey/Dragonfly KV and pub/sub surface used by the
// panel proxy.
type ValkeyClient interface {
	Ping(ctx context.Context) error
	SetRoute(ctx context.Context, hostname string, route *RouteInfo) error
	GetRoute(ctx context.Context, hostname string) (*RouteInfo, error)
	DeleteRoute(ctx context.Context, hostname string) error
	Publish(ctx context.Context, channel string, message string) error
	Subscribe(ctx context.Context, channel string, onMessage func(channel, message string)) error
	Close() error
}

// RespClient implements a lightweight Go-native Redis RESP protocol client.
type RespClient struct {
	addr     string
	password string

	// mu gates admission against Close. Never hold it across network I/O.
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	active sync.WaitGroup

	command chan struct{} // serializes access to conn, including reconnects
	conn    *respConn
}

type respConn struct {
	net.Conn
	reader *bufio.Reader
}

// NewRespClient creates a new RESP client for Valkey or Dragonfly.
func NewRespClient(addr string, password ...string) *RespClient {
	cleanAddr := addr
	if strings.HasPrefix(cleanAddr, "redis://") {
		cleanAddr = strings.TrimPrefix(cleanAddr, "redis://")
	} else if strings.HasPrefix(cleanAddr, "valkey://") {
		cleanAddr = strings.TrimPrefix(cleanAddr, "valkey://")
	} else if strings.HasPrefix(cleanAddr, "tcp://") {
		cleanAddr = strings.TrimPrefix(cleanAddr, "tcp://")
	}

	var pass string
	if len(password) > 0 {
		pass = password[0]
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &RespClient{
		addr:     cleanAddr,
		password: pass,
		ctx:      ctx,
		cancel:   cancel,
		command:  make(chan struct{}, 1),
	}
}

// begin ties an operation to both its caller and the client lifetime.
func (c *RespClient) begin(ctx context.Context) (context.Context, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return nil, nil, net.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c.active.Add(1)
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
		c.active.Done()
	}, nil
}

func (c *RespClient) dial(ctx context.Context) (*respConn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to valkey at %s: %w", c.addr, err)
	}
	r := &respConn{Conn: conn, reader: bufio.NewReader(conn)}
	if c.password != "" {
		if _, err := r.execute(ctx, "AUTH", c.password); err != nil {
			_ = r.Close()
			return nil, fmt.Errorf("valkey authentication failed: %w", err)
		}
	}
	return r, nil
}

func (r *respConn) execute(ctx context.Context, args ...string) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = r.Close() })
	var result any
	_, err := io.WriteString(r, formatRESPCommand(args...))
	if err == nil {
		result, err = parseRESP(r.reader)
	}
	// Never hand a connection back to another command if cancellation won.
	if !stop() {
		return nil, ctx.Err()
	}
	return result, err
}

func (c *RespClient) executeCommand(ctx context.Context, args ...string) (any, error) {
	ctx, done, err := c.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, respTimeout)
	defer cancel()
	select {
	case c.command <- struct{}{}:
		defer func() { <-c.command }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// A queued command can win the slot before its cancellation callback runs.
	if c.ctx.Err() != nil {
		return nil, net.ErrClosed
	}
	if c.conn == nil {
		c.conn, err = c.dial(ctx)
		if err != nil {
			return nil, err
		}
	}
	res, err := c.conn.execute(ctx, args...)
	if err != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	return res, err
}

// Ping checks the Valkey connection.
func (c *RespClient) Ping(ctx context.Context) error {
	res, err := c.executeCommand(ctx, "PING")
	if err != nil {
		return err
	}
	if s, ok := res.(string); ok && strings.EqualFold(s, "PONG") {
		return nil
	}
	return nil
}

// SetRoute stores a route under the shared key prefix.
func (c *RespClient) SetRoute(ctx context.Context, hostname string, route *RouteInfo) error {
	data, err := json.Marshal(route)
	if err != nil {
		return fmt.Errorf("failed to marshal route info: %w", err)
	}
	key := ValkeyRouteKeyPrefix + hostname
	_, err = c.executeCommand(ctx, "SET", key, string(data))
	return err
}

// GetRoute loads a stored route.
func (c *RespClient) GetRoute(ctx context.Context, hostname string) (*RouteInfo, error) {
	key := ValkeyRouteKeyPrefix + hostname
	res, err := c.executeCommand(ctx, "GET", key)
	if err != nil {
		return nil, err
	}
	dataStr, ok := res.(string)
	if !ok || dataStr == "" {
		return nil, errors.New("route not found")
	}

	var info RouteInfo
	if err := json.Unmarshal([]byte(dataStr), &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// DeleteRoute removes a stored route.
func (c *RespClient) DeleteRoute(ctx context.Context, hostname string) error {
	key := ValkeyRouteKeyPrefix + hostname
	_, err := c.executeCommand(ctx, "DEL", key)
	return err
}

// Publish sends a pub/sub message.
func (c *RespClient) Publish(ctx context.Context, channel string, message string) error {
	_, err := c.executeCommand(ctx, "PUBLISH", channel, message)
	return err
}

// Subscribe listens on a channel until ctx is canceled or the client is closed.
func (c *RespClient) Subscribe(ctx context.Context, channel string, onMessage func(channel, message string)) error {
	ctx, done, err := c.begin(ctx)
	if err != nil {
		return err
	}
	setup, cancel := context.WithTimeout(ctx, respTimeout)
	defer cancel()
	conn, err := c.dial(setup)
	if err != nil {
		done()
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	cleanup := func() {
		stop()
		_ = conn.Close()
		done()
	}
	// Each subscription owns a fresh connection. Confirm the first and only
	// channel before reporting success; idle reads have no setup deadline.
	reply, err := conn.execute(setup, "SUBSCRIBE", channel)
	if err != nil {
		cleanup()
		return fmt.Errorf("subscribe to route updates: %w", err)
	}
	ack, ok := reply.([]any)
	if !ok || len(ack) != 3 || ack[0] != "subscribe" || ack[1] != channel || ack[2] != int64(1) {
		cleanup()
		return errors.New("invalid Valkey subscription acknowledgement")
	}

	go func() {
		defer cleanup()
		for ctx.Err() == nil {
			val, err := parseRESP(conn.reader)
			if err != nil || ctx.Err() != nil {
				return
			}

			if arr, ok := val.([]any); ok && len(arr) == 3 {
				msgType, _ := arr[0].(string)
				ch, _ := arr[1].(string)
				msg, _ := arr[2].(string)
				if strings.EqualFold(msgType, "message") && ch == channel {
					onMessage(ch, msg)
				}
			}
		}
	}()

	return nil
}

// Close interrupts outstanding I/O, joins subscriptions and prevents redial.
// A subscription callback must return rather than calling Close itself.
func (c *RespClient) Close() error {
	c.mu.Lock()
	c.cancel()
	c.mu.Unlock()
	c.active.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		err := c.conn.Close()
		c.conn = nil
		return err
	}
	return nil
}

func formatRESPCommand(args ...string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&sb, "$%d\r\n%s\r\n", len(arg), arg)
	}
	return sb.String()
}

func parseRESP(r *bufio.Reader) (any, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimSuffix(line, "\r\n")
	line = strings.TrimSuffix(line, "\n")
	if len(line) == 0 {
		return nil, errors.New("empty resp line")
	}

	prefix := line[0]
	content := line[1:]

	switch prefix {
	case '+':
		return content, nil
	case '-':
		return nil, errors.New(content)
	case ':':
		return strconv.ParseInt(content, 10, 64)
	case '$':
		length, err := strconv.Atoi(content)
		if err != nil {
			return nil, err
		}
		if length == -1 {
			return "", nil
		}
		buf := make([]byte, length)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		if _, err := r.ReadString('\n'); err != nil {
			return nil, err
		}
		return string(buf), nil
	case '*':
		length, err := strconv.Atoi(content)
		if err != nil {
			return nil, err
		}
		if length == -1 {
			return nil, nil
		}
		items := make([]any, length)
		for i := 0; i < length; i++ {
			item, err := parseRESP(r)
			if err != nil {
				return nil, err
			}
			items[i] = item
		}
		return items, nil
	default:
		return nil, fmt.Errorf("unknown resp prefix: %c", prefix)
	}
}

// MockValkeyClient provides an in-memory client for testing or standalone execution.
type MockValkeyClient struct {
	mu          sync.RWMutex
	routes      map[string]*RouteInfo
	subscribers map[string][]func(channel, message string)
	closed      bool
}

// NewMockValkeyClient returns an in-memory Valkey client.
func NewMockValkeyClient() *MockValkeyClient {
	return &MockValkeyClient{
		routes:      make(map[string]*RouteInfo),
		subscribers: make(map[string][]func(channel, message string)),
	}
}

// Ping reports whether the mock client is still open.
func (m *MockValkeyClient) Ping(ctx context.Context) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return errors.New("client closed")
	}
	return nil
}

// SetRoute stores a route in memory.
func (m *MockValkeyClient) SetRoute(ctx context.Context, hostname string, route *RouteInfo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("client closed")
	}
	m.routes[hostname] = route
	return nil
}

// GetRoute loads a route from memory.
func (m *MockValkeyClient) GetRoute(ctx context.Context, hostname string) (*RouteInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, errors.New("client closed")
	}
	r, ok := m.routes[hostname]
	if !ok {
		return nil, errors.New("route not found")
	}
	return r, nil
}

// DeleteRoute removes a route from memory.
func (m *MockValkeyClient) DeleteRoute(ctx context.Context, hostname string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("client closed")
	}
	delete(m.routes, hostname)
	return nil
}

// Publish delivers a message to in-memory subscribers.
func (m *MockValkeyClient) Publish(ctx context.Context, channel string, message string) error {
	m.mu.RLock()
	callbacks := append([]func(channel, message string){}, m.subscribers[channel]...)
	m.mu.RUnlock()

	for _, cb := range callbacks {
		go cb(channel, message)
	}
	return nil
}

// Subscribe registers an in-memory callback.
func (m *MockValkeyClient) Subscribe(ctx context.Context, channel string, onMessage func(channel, message string)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("client closed")
	}
	m.subscribers[channel] = append(m.subscribers[channel], onMessage)
	return nil
}

// Close marks the mock client closed.
func (m *MockValkeyClient) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.subscribers = make(map[string][]func(channel, message string))
	return nil
}
