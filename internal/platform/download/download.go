// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package download

import (
	"errors"
	"os"
	"sync"
	"time"

	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/google/uuid"
)

var (
	ErrSessionNotFound = errors.New("download session not found")
	ErrSessionExpired  = errors.New("download session expired")
)

// A prepared download
type Session struct {
	ID          string
	FilePath    string // file to serve
	Filename    string // suggested download filename
	TotalSize   int64
	DeleteAfter bool // if true, file is deleted on session cleanup
	ExpiresAt   time.Time

	// ServerID is the server this file belongs to and CreatorUserID the user
	// who requested it. The stream handler serves bytes straight off disk
	// using only the session id, so without these it can only enforce a
	// global permission - meaning any user holding files:read anywhere could
	// fetch another user's download if they learned the id.
	ServerID      string
	CreatorUserID string
}

// Handles download sessions and their temp-file lifecycle
type Manager struct {
	sessions   map[string]*Session
	mu         sync.RWMutex
	tempDir    string
	sessionTTL time.Duration
	log        *logger.Logger

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	doneCh    chan struct{}
}

// NewManager creates and starts a download manager.
func NewManager(tempDir string, sessionTTL time.Duration, log *logger.Logger) *Manager {
	m := NewUnstartedManager(tempDir, sessionTTL, log)
	m.Start()
	return m
}

// NewUnstartedManager defers directory creation and cleanup until Start.
func NewUnstartedManager(tempDir string, sessionTTL time.Duration, log *logger.Logger) *Manager {
	return &Manager{
		sessions:   make(map[string]*Session),
		tempDir:    tempDir,
		sessionTTL: sessionTTL,
		log:        log,
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
}

// Start prepares the temp directory and starts cleanup once, unless already stopped.
func (m *Manager) Start() {
	m.startOnce.Do(func() {
		if err := os.MkdirAll(m.tempDir, 0755); err != nil {
			m.log.Error("Failed to create download temp directory: %v", err)
		}
		go m.cleanupLoop()
	})
}

func (m *Manager) TempDir() string {
	return m.tempDir
}

// Registers a file that is ready to be downloaded. Deletes file on cleanup if deleteAfter is true
func (m *Manager) InitSession(filePath, filename string, totalSize int64, deleteAfter bool) *Session {
	return m.InitSessionFor(filePath, filename, totalSize, deleteAfter, "", "")
}

// InitSessionFor creates a download session bound to an owning server and
// creating user, so the stream handler can authorize per-server instead of
// globally.
func (m *Manager) InitSessionFor(filePath, filename string, totalSize int64, deleteAfter bool, serverID, creatorUserID string) *Session {
	session := &Session{
		ID:            uuid.New().String(),
		FilePath:      filePath,
		Filename:      filename,
		TotalSize:     totalSize,
		DeleteAfter:   deleteAfter,
		ExpiresAt:     time.Now().Add(m.sessionTTL),
		ServerID:      serverID,
		CreatorUserID: creatorUserID,
	}

	m.mu.Lock()
	m.sessions[session.ID] = session
	m.mu.Unlock()

	m.log.Info("Download session created: %s (file: %s, size: %d)", session.ID, filename, totalSize)
	return session
}

// Get session by ID
func (m *Manager) GetSession(id string) (*Session, error) {
	m.mu.RLock()
	session, exists := m.sessions[id]
	m.mu.RUnlock()

	if !exists {
		return nil, ErrSessionNotFound
	}

	if time.Now().After(session.ExpiresAt) {
		m.cleanupSession(id)
		return nil, ErrSessionExpired
	}

	return session, nil
}

// Cleanup session and its temp file
func (m *Manager) CleanupSession(id string) {
	m.cleanupSession(id)
}

// Stop joins cleanup and releases the remaining sessions once.
func (m *Manager) Stop() {
	m.stopOnce.Do(func() {
		// If Stop wins startup, no loop will signal completion or start later.
		m.startOnce.Do(func() { close(m.doneCh) })
		close(m.stopCh)
		<-m.doneCh
		m.releaseSessions()
	})
}

func (m *Manager) releaseSessions() {
	m.mu.Lock()
	defer m.mu.Unlock()

	for id, session := range m.sessions {
		if session.DeleteAfter && session.FilePath != "" {
			os.Remove(session.FilePath)
		}
		delete(m.sessions, id)
	}
}

func (m *Manager) cleanupLoop() {
	defer close(m.doneCh)
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m.cleanupExpired()
		case <-m.stopCh:
			return
		}
	}
}

func (m *Manager) cleanupExpired() {
	m.mu.RLock()
	var expired []string
	now := time.Now()
	for id, session := range m.sessions {
		if now.After(session.ExpiresAt) {
			expired = append(expired, id)
		}
	}
	m.mu.RUnlock()

	for _, id := range expired {
		m.cleanupSession(id)
	}

	if len(expired) > 0 {
		m.log.Info("Cleaned up %d expired download sessions", len(expired))
	}
}

func (m *Manager) cleanupSession(id string) {
	m.mu.Lock()
	session, exists := m.sessions[id]
	if exists {
		delete(m.sessions, id)
	}
	m.mu.Unlock()

	if !exists {
		return
	}

	if session.DeleteAfter && session.FilePath != "" {
		os.Remove(session.FilePath)
	}
}
