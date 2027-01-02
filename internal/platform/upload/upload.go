// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package upload

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/google/uuid"
)

var (
	ErrSessionNotFound  = errors.New("upload session not found")
	ErrSessionExpired   = errors.New("upload session expired")
	ErrSessionCompleted = errors.New("upload session already completed")
	ErrInvalidChunk     = errors.New("invalid chunk index")
	ErrChunkExists      = errors.New("chunk already received")
	ErrFileTooLarge     = errors.New("file exceeds maximum allowed size")
	ErrInvalidChunkSize = errors.New("invalid chunk size")
	ErrChunkTooLarge    = errors.New("chunk exceeds declared chunk size")
	ErrUploadOverflow   = errors.New("chunk would exceed declared total size")
	ErrInvalidOffset    = errors.New("invalid upload offset")
	ErrOwnerMismatch    = errors.New("upload session owner mismatch")
)

// Session represents an active upload session
type Session struct {
	ID             string
	Filename       string
	TotalSize      int64
	ChunkSize      int32
	TotalChunks    int32
	ReceivedChunks map[int32]bool
	BytesReceived  int64
	TempPath       string
	ExpiresAt      time.Time
	Completed      bool
	// OwnerUserID binds a session created with a real user context to that
	// user. An empty value marks a legacy or internal unowned session.
	OwnerUserID string
	mu          sync.Mutex
	streamMu    sync.Mutex
	file        *os.File
}

// Manager handles upload sessions
type Manager struct {
	sessions      map[string]*Session
	mu            sync.RWMutex
	tempDir       string
	sessionTTL    time.Duration
	maxUploadSize int64
	log           *logger.Logger

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	doneCh    chan struct{}
}

// NewManager creates and starts an upload manager.
func NewManager(tempDir string, sessionTTL time.Duration, maxUploadSize int64, log *logger.Logger) *Manager {
	m := NewUnstartedManager(tempDir, sessionTTL, maxUploadSize, log)
	m.Start()
	return m
}

// NewUnstartedManager defers directory creation and cleanup until Start.
func NewUnstartedManager(tempDir string, sessionTTL time.Duration, maxUploadSize int64, log *logger.Logger) *Manager {
	return &Manager{
		sessions:      make(map[string]*Session),
		tempDir:       tempDir,
		sessionTTL:    sessionTTL,
		maxUploadSize: maxUploadSize,
		log:           log,
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
}

// Start prepares the temp directory and starts cleanup once, unless already stopped.
func (m *Manager) Start() {
	m.startOnce.Do(func() {
		if err := os.MkdirAll(m.tempDir, 0755); err != nil {
			m.log.Error("Failed to create upload temp directory: %v", err)
		}
		go m.cleanupLoop()
	})
}

// InitSession creates a new unowned upload session. Callers with a real user
// context must use InitSessionFor so the session is bound to that user.
func (m *Manager) InitSession(filename string, totalSize int64, chunkSize int32) (*Session, error) {
	return m.InitSessionFor(filename, totalSize, chunkSize, "")
}

// InitSessionFor creates an upload session owned by ownerUserID. An empty
// owner keeps the legacy unowned behavior for internal and test callers.
func (m *Manager) InitSessionFor(filename string, totalSize int64, chunkSize int32, ownerUserID string) (*Session, error) {
	// Validate chunk size first: InitSession must not rely on an upstream
	// caller having checked it (a non-positive size would divide by zero below).
	if chunkSize <= 0 {
		return nil, fmt.Errorf("%w: %d", ErrInvalidChunkSize, chunkSize)
	}
	if totalSize < 0 {
		return nil, fmt.Errorf("%w: negative total size %d", ErrFileTooLarge, totalSize)
	}

	// Validate max upload size
	if m.maxUploadSize > 0 && totalSize > m.maxUploadSize {
		return nil, ErrFileTooLarge
	}

	// Calculate total chunks
	totalChunks := int32((totalSize + int64(chunkSize) - 1) / int64(chunkSize))
	if totalChunks == 0 {
		totalChunks = 1
	}

	// Generate session ID
	sessionID := uuid.New().String()

	// Create temp file path
	tempPath := filepath.Join(m.tempDir, fmt.Sprintf("upload-%s-%s", sessionID, sanitizeFilename(filename)))

	// Create and open temp file
	file, err := os.Create(tempPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}

	// Pre-allocate file size for efficient random writes
	if err := file.Truncate(totalSize); err != nil {
		file.Close()
		os.Remove(tempPath)
		return nil, fmt.Errorf("failed to allocate file space: %w", err)
	}

	session := &Session{
		ID:             sessionID,
		Filename:       filename,
		TotalSize:      totalSize,
		ChunkSize:      chunkSize,
		TotalChunks:    totalChunks,
		ReceivedChunks: make(map[int32]bool),
		BytesReceived:  0,
		TempPath:       tempPath,
		ExpiresAt:      time.Now().Add(m.sessionTTL),
		Completed:      false,
		OwnerUserID:    ownerUserID,
		file:           file,
	}

	m.mu.Lock()
	m.sessions[sessionID] = session
	m.mu.Unlock()

	m.log.Info("Upload session created: %s (file: %s, size: %d, chunks: %d)", sessionID, filename, totalSize, totalChunks)

	return session, nil
}

// GetSession retrieves an unowned session by ID.
func (m *Manager) GetSession(id string) (*Session, error) {
	return m.getSession(id, "")
}

// GetSessionFor retrieves a session by ID and enforces its owner binding.
func (m *Manager) GetSessionFor(id, ownerUserID string) (*Session, error) {
	return m.getSession(id, ownerUserID)
}

func (m *Manager) getSession(id, ownerUserID string) (*Session, error) {
	m.mu.RLock()
	session, exists := m.sessions[id]
	m.mu.RUnlock()

	if !exists {
		return nil, ErrSessionNotFound
	}

	if session.OwnerUserID != "" && session.OwnerUserID != ownerUserID {
		return nil, ErrOwnerMismatch
	}

	if time.Now().After(session.ExpiresAt) {
		m.cleanupSession(id)
		return nil, ErrSessionExpired
	}

	return session, nil
}

// WriteChunk writes a chunk to an unowned session's temp file.
func (m *Manager) WriteChunk(sessionID string, chunkIndex int32, data []byte) (completed bool, err error) {
	return m.writeChunk(sessionID, "", chunkIndex, data)
}

// WriteChunkFor writes a chunk after enforcing the session's owner binding.
func (m *Manager) WriteChunkFor(sessionID, ownerUserID string, chunkIndex int32, data []byte) (completed bool, err error) {
	return m.writeChunk(sessionID, ownerUserID, chunkIndex, data)
}

func (m *Manager) writeChunk(sessionID, ownerUserID string, chunkIndex int32, data []byte) (completed bool, err error) {
	session, err := m.getSession(sessionID, ownerUserID)
	if err != nil {
		return false, err
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if session.Completed {
		return true, ErrSessionCompleted
	}

	// Validate chunk index
	if chunkIndex < 0 || chunkIndex >= session.TotalChunks {
		return false, ErrInvalidChunk
	}

	// Check if chunk already received
	if session.ReceivedChunks[chunkIndex] {
		// Allow re-upload of same chunk (idempotent)
		return session.Completed, nil
	}

	// Validate chunk size before touching disk: an oversized chunk (or a
	// replayed chunk counted twice) must never push BytesReceived or disk
	// usage past the declared total. All checks run before the write so a
	// rejected chunk leaves no partial bytes and no counter change.
	if int64(len(data)) > int64(session.ChunkSize) {
		return false, fmt.Errorf("%w: got %d bytes, max %d", ErrChunkTooLarge, len(data), session.ChunkSize)
	}
	if session.BytesReceived+int64(len(data)) > session.TotalSize {
		return false, fmt.Errorf("%w: received %d + %d exceeds total %d",
			ErrUploadOverflow, session.BytesReceived, len(data), session.TotalSize)
	}
	// Calculate offset for this chunk
	writeOffset := int64(chunkIndex) * int64(session.ChunkSize)
	if writeOffset+int64(len(data)) > session.TotalSize {
		return false, fmt.Errorf("%w: chunk %d (%d bytes at offset %d) exceeds total %d",
			ErrUploadOverflow, chunkIndex, len(data), writeOffset, session.TotalSize)
	}

	// Write data at offset
	_, err = session.file.WriteAt(data, writeOffset)
	if err != nil {
		return false, fmt.Errorf("failed to write chunk: %w", err)
	}

	// Mark chunk as received
	session.ReceivedChunks[chunkIndex] = true
	session.BytesReceived += int64(len(data))

	// Check if all chunks received
	if len(session.ReceivedChunks) >= int(session.TotalChunks) {
		session.Completed = true
		// Sync and close the file
		if err := session.file.Sync(); err != nil {
			m.log.Error("Failed to sync file for session %s: %v", sessionID, err)
		}
		if err := session.file.Close(); err != nil {
			m.log.Error("Failed to close file for session %s: %v", sessionID, err)
		}
		session.file = nil
		m.log.Info("Upload session completed: %s", sessionID)
	}

	return session.Completed, nil
}

// WriteStream writes data from a reader to an unowned session at the offset.
func (m *Manager) WriteStream(sessionID string, r io.Reader, offset int64) (bytesWritten int64, completed bool, err error) {
	return m.writeStream(sessionID, "", r, offset)
}

// WriteStreamFor writes a stream after enforcing the session's owner binding.
func (m *Manager) WriteStreamFor(sessionID, ownerUserID string, r io.Reader, offset int64) (bytesWritten int64, completed bool, err error) {
	return m.writeStream(sessionID, ownerUserID, r, offset)
}

func (m *Manager) writeStream(sessionID, ownerUserID string, r io.Reader, offset int64) (bytesWritten int64, completed bool, err error) {
	session, err := m.getSession(sessionID, ownerUserID)
	if err != nil {
		return 0, false, err
	}
	// A stream updates BytesReceived and may close the shared file when it
	// completes. Serialize streams so concurrent requests cannot overwrite
	// each other's ranges or race with that close.
	session.streamMu.Lock()
	defer session.streamMu.Unlock()
	if offset < 0 || offset > session.TotalSize {
		return 0, false, fmt.Errorf("%w: %d for total size %d", ErrInvalidOffset, offset, session.TotalSize)
	}

	// Validate state under lock
	session.mu.Lock()
	if session.Completed {
		session.mu.Unlock()
		return 0, true, ErrSessionCompleted
	}
	file := session.file
	if file == nil {
		session.mu.Unlock()
		return 0, false, errors.New("session file not open")
	}
	session.mu.Unlock()

	buf := make([]byte, 256*1024) // 256KB read buffer
	pos := offset

	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			if pos+int64(n) > session.TotalSize {
				return pos - offset, false, fmt.Errorf("%w: stream at offset %d exceeds total size %d",
					ErrUploadOverflow, pos, session.TotalSize)
			}
			_, writeErr := file.WriteAt(buf[:n], pos)
			if writeErr != nil {
				return pos - offset, false, fmt.Errorf("failed to write: %w", writeErr)
			}
			pos += int64(n)

			// Update progress under lock (brief hold)
			session.mu.Lock()
			session.BytesReceived = pos
			session.mu.Unlock()
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return pos - offset, false, readErr
		}
	}

	// Check completion under lock
	session.mu.Lock()
	defer session.mu.Unlock()

	if session.BytesReceived >= session.TotalSize && !session.Completed {
		session.Completed = true
		if err := session.file.Sync(); err != nil {
			m.log.Error("Failed to sync file for session %s: %v", sessionID, err)
		}
		if err := session.file.Close(); err != nil {
			m.log.Error("Failed to close file for session %s: %v", sessionID, err)
		}
		session.file = nil
		m.log.Info("Upload session completed (stream): %s", sessionID)
	}

	return pos - offset, session.Completed, nil
}

// GetMissingChunks returns missing chunk indices for an unowned session.
func (m *Manager) GetMissingChunks(sessionID string) ([]int32, error) {
	return m.getMissingChunks(sessionID, "")
}

// GetMissingChunksFor returns missing chunk indices after enforcing ownership.
func (m *Manager) GetMissingChunksFor(sessionID, ownerUserID string) ([]int32, error) {
	return m.getMissingChunks(sessionID, ownerUserID)
}

func (m *Manager) getMissingChunks(sessionID, ownerUserID string) ([]int32, error) {
	session, err := m.getSession(sessionID, ownerUserID)
	if err != nil {
		return nil, err
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	var missing []int32
	for i := int32(0); i < session.TotalChunks; i++ {
		if !session.ReceivedChunks[i] {
			missing = append(missing, i)
		}
	}

	return missing, nil
}

// GetTempPath returns the temp path for a completed unowned session.
func (m *Manager) GetTempPath(sessionID string) (string, string, error) {
	return m.getTempPath(sessionID, "", false)
}

// GetTempPathFor returns the temp path after enforcing the owner binding.
func (m *Manager) GetTempPathFor(sessionID, ownerUserID string) (string, string, error) {
	return m.getTempPath(sessionID, ownerUserID, false)
}

// GetOwnedTempPathFor refuses legacy unowned sessions for authenticated callers.
func (m *Manager) GetOwnedTempPathFor(sessionID, ownerUserID string) (string, string, error) {
	return m.getTempPath(sessionID, ownerUserID, true)
}

func (m *Manager) getTempPath(sessionID, ownerUserID string, exactOwner bool) (string, string, error) {
	session, err := m.getSession(sessionID, ownerUserID)
	if err != nil {
		return "", "", err
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	if exactOwner && session.OwnerUserID != ownerUserID {
		return "", "", ErrOwnerMismatch
	}
	if !session.Completed {
		return "", "", errors.New("upload not completed")
	}

	return session.TempPath, session.Filename, nil
}

// GetSessionStatus returns the status of an unowned session.
func (m *Manager) GetSessionStatus(sessionID string) (bytesReceived int64, totalBytes int64, chunksReceived int32, totalChunks int32, completed bool, tempPath string, err error) {
	return m.getSessionStatus(sessionID, "")
}

// GetSessionStatusFor returns the status after enforcing the owner binding.
func (m *Manager) GetSessionStatusFor(sessionID, ownerUserID string) (bytesReceived int64, totalBytes int64, chunksReceived int32, totalChunks int32, completed bool, tempPath string, err error) {
	return m.getSessionStatus(sessionID, ownerUserID)
}

func (m *Manager) getSessionStatus(sessionID, ownerUserID string) (bytesReceived int64, totalBytes int64, chunksReceived int32, totalChunks int32, completed bool, tempPath string, err error) {
	session, err := m.getSession(sessionID, ownerUserID)
	if err != nil {
		return 0, 0, 0, 0, false, "", err
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	tempPathResult := ""
	if session.Completed {
		tempPathResult = session.TempPath
	}

	return session.BytesReceived, session.TotalSize, int32(len(session.ReceivedChunks)), session.TotalChunks, session.Completed, tempPathResult, nil
}

// Cancel cancels an unowned upload session and cleans up.
func (m *Manager) Cancel(sessionID string) error {
	return m.cancel(sessionID, "")
}

// CancelFor cancels a session after enforcing its owner binding.
func (m *Manager) CancelFor(sessionID, ownerUserID string) error {
	return m.cancel(sessionID, ownerUserID)
}

func (m *Manager) cancel(sessionID, ownerUserID string) error {
	m.mu.Lock()
	session, exists := m.sessions[sessionID]
	if !exists {
		m.mu.Unlock()
		return ErrSessionNotFound
	}
	if session.OwnerUserID != "" && session.OwnerUserID != ownerUserID {
		m.mu.Unlock()
		return ErrOwnerMismatch
	}
	delete(m.sessions, sessionID)
	m.mu.Unlock()

	session.mu.Lock()
	defer session.mu.Unlock()

	// Close file if open
	if session.file != nil {
		session.file.Close()
		session.file = nil
	}

	// Remove temp file
	if session.TempPath != "" {
		os.Remove(session.TempPath)
	}

	m.log.Info("Upload session cancelled: %s", sessionID)
	return nil
}

// CleanupSession removes a session after the file has been moved to its destination
func (m *Manager) CleanupSession(sessionID string) error {
	m.mu.Lock()
	session, exists := m.sessions[sessionID]
	if exists {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()

	if !exists {
		return nil // Already cleaned up
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	// Close file if open
	if session.file != nil {
		session.file.Close()
		session.file = nil
	}

	// Note: Don't remove temp file here - it should be moved by the caller
	m.log.Info("Upload session cleaned up: %s", sessionID)
	return nil
}

// CleanupSessionFor removes a session after enforcing its owner binding.
func (m *Manager) CleanupSessionFor(sessionID, ownerUserID string) error {
	if _, err := m.getSession(sessionID, ownerUserID); err != nil {
		return err
	}
	return m.CleanupSession(sessionID)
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
		session.mu.Lock()
		if session.file != nil {
			session.file.Close()
		}
		if session.TempPath != "" {
			os.Remove(session.TempPath)
		}
		session.mu.Unlock()
		delete(m.sessions, id)
	}
}

// cleanupLoop periodically cleans up expired sessions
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

// cleanupExpired removes all expired sessions
func (m *Manager) cleanupExpired() {
	m.mu.Lock()
	var expired []string
	now := time.Now()
	for id, session := range m.sessions {
		if now.After(session.ExpiresAt) {
			expired = append(expired, id)
		}
	}
	m.mu.Unlock()

	for _, id := range expired {
		m.cleanupSession(id)
	}

	if len(expired) > 0 {
		m.log.Info("Cleaned up %d expired upload sessions", len(expired))
	}
}

// cleanupSession removes a single session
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

	session.mu.Lock()
	defer session.mu.Unlock()

	if session.file != nil {
		session.file.Close()
		session.file = nil
	}

	if session.TempPath != "" {
		os.Remove(session.TempPath)
	}
}

// sanitizeFilename removes potentially dangerous characters from filename
func sanitizeFilename(filename string) string {
	// Replace path separators and other potentially dangerous characters
	result := make([]byte, 0, len(filename))
	for i := 0; i < len(filename); i++ {
		c := filename[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			result = append(result, c)
		}
	}
	if len(result) == 0 {
		return "upload"
	}
	return string(result)
}
