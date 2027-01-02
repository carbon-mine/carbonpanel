// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package download

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"carbonmine.dev/panel/internal/platform/logger"
)

func TestDownloadSession_Lifecycle(t *testing.T) {
	m := NewManager(t.TempDir(), time.Hour, logger.New())
	defer m.Stop()

	if got := m.TempDir(); got == "" {
		t.Error("empty temp dir")
	}

	file := filepath.Join(t.TempDir(), "payload.zip")
	if err := os.WriteFile(file, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := m.InitSession(file, "payload.zip", 7, false)
	if sess.ID == "" || sess.TotalSize != 7 {
		t.Errorf("session = %+v", sess)
	}

	got, err := m.GetSession(sess.ID)
	if err != nil || got.Filename != "payload.zip" {
		t.Errorf("get = %+v, %v", got, err)
	}
	if _, err := m.GetSession("missing"); err != ErrSessionNotFound {
		t.Errorf("missing = %v, want ErrSessionNotFound", err)
	}

	m.CleanupSession(sess.ID)
	if _, err := m.GetSession(sess.ID); err != ErrSessionNotFound {
		t.Errorf("after cleanup = %v, want ErrSessionNotFound", err)
	}
	// File stays: DeleteAfter was false.
	if _, err := os.Stat(file); err != nil {
		t.Errorf("source file removed: %v", err)
	}
	// Unknown cleanup is a safe no-op.
	m.CleanupSession("missing")
}

func TestDownloadSession_ExpiryAndDeleteAfter(t *testing.T) {
	m := NewManager(t.TempDir(), time.Hour, logger.New())
	defer m.Stop()

	file := filepath.Join(t.TempDir(), "ephemeral.zip")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := m.InitSession(file, "ephemeral.zip", 1, true)
	sess.ExpiresAt = time.Now().Add(-time.Minute)

	if _, err := m.GetSession(sess.ID); err != ErrSessionExpired {
		t.Errorf("expired = %v, want ErrSessionExpired", err)
	}

	m.CleanupSession(sess.ID)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("delete-after file survives: %v", err)
	}
}

func TestCleanupExpired_RemovesStaleKeepsFresh(t *testing.T) {
	m := NewManager(t.TempDir(), time.Hour, logger.New())
	defer m.Stop()

	staleFile := filepath.Join(t.TempDir(), "stale.zip")
	if err := os.WriteFile(staleFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := m.InitSession(staleFile, "stale.zip", 1, true)
	stale.ExpiresAt = time.Now().Add(-time.Minute)

	fresh := m.InitSession(staleFile, "fresh.zip", 1, false)
	fresh.ExpiresAt = time.Now().Add(time.Hour)

	m.cleanupExpired()

	if _, err := m.GetSession(stale.ID); err != ErrSessionExpired && err != ErrSessionNotFound {
		t.Errorf("stale session = %v", err)
	}
	if _, err := m.GetSession(fresh.ID); err != nil {
		t.Errorf("fresh session swept: %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Error("delete-after file survives expiry sweep")
	}
}

func TestManagerCleanupLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		log := logger.New()
		m := NewUnstartedManager(dir, 6*time.Minute, log)
		defer m.Stop()
		keep := filepath.Join(dir, "keep.bin")
		if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		stalePath := filepath.Join(dir, "stale.zip")
		if err := os.WriteFile(stalePath, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		m.InitSession(stalePath, "stale.zip", 1, true)
		// Let two cleanup intervals elapse on the fake clock before Start.
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if _, err := os.Stat(stalePath); err != nil {
			t.Fatalf("session swept before Start: %v", err)
		}
		m.Start()
		m.Start()
		freshPath := filepath.Join(dir, "fresh.zip")
		if err := os.WriteFile(freshPath, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		m.InitSession(freshPath, "fresh.zip", 1, true)
		m.InitSession(keep, "keep.bin", 4, false)

		// Hold the real cleanup loop in its final log write after the first sweep.
		reader, writer := io.Pipe()
		release := func() { _ = reader.Close() }
		defer release()
		log.SetOutput(writer)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
			t.Fatalf("expired file after cleanup tick: %v", err)
		}
		stopped := make(chan struct{})
		go func() {
			m.Stop()
			close(stopped)
		}()
		<-m.stopCh
		synctest.Wait()
		select {
		case <-stopped:
			t.Error("Stop returned with the cleanup loop still running")
		default:
		}
		if _, err := os.Stat(freshPath); err != nil {
			t.Errorf("fresh file removed before join: %v", err)
		}
		release()
		<-stopped
		if _, err := os.Stat(freshPath); !os.IsNotExist(err) {
			t.Errorf("session file after Stop: %v", err)
		}
		if got, err := os.ReadFile(keep); err != nil || string(got) != "keep" {
			t.Errorf("retained file after Stop: %q, %v", got, err)
		}
	})
}

func TestManagerStopBeforeStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	m := NewUnstartedManager(dir, time.Minute, logger.New())
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("temp directory before Start: %v", err)
	}
	m.Stop()
	m.Start()
	m.Stop()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("temp directory after stopped manager started: %v", err)
	}
}

func TestManagerConcurrentStartStop(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	m := NewUnstartedManager(dir, time.Minute, logger.New())
	var calls sync.WaitGroup
	for range 8 {
		calls.Go(m.Start)
		calls.Go(m.Stop)
	}
	calls.Wait()
	select {
	case <-m.doneCh:
	default:
		t.Fatal("cleanup still running after concurrent Stop")
	}
}
