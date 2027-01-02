// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package logger

import (
	"bytes"
	"context"
	"io"
	"testing"
	"testing/synctest"
)

// The demultiplexer can already be reading the next header when delivery of
// the previous record stops. Hold that read even after the body is closed.
type heldLogBody struct {
	frame   *bytes.Reader
	reading chan struct{}
	closed  chan struct{}
	release chan struct{}
}

func (b *heldLogBody) Read(p []byte) (int, error) {
	if b.frame.Len() > 0 {
		return b.frame.Read(p)
	}
	close(b.reading)
	<-b.release
	return 0, io.EOF
}

func (b *heldLogBody) Close() error {
	close(b.closed)
	return nil
}

func TestStreamDockerLogRecordsJoinsDemultiplexer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body := &heldLogBody{
			frame:   bytes.NewReader(testDockerLogFrame(false, "ready\n")),
			reading: make(chan struct{}),
			closed:  make(chan struct{}),
			release: make(chan struct{}),
		}
		result := make(chan error, 1)
		go func() {
			stopDelivery := func(dockerLogRecord) error {
				<-body.reading
				return context.Canceled
			}
			_, err := streamDockerLogRecords(body, false, func([]byte) bool { return false }, func() []byte { return nil }, stopDelivery)
			result <- err
		}()
		synctest.Wait()
		select {
		case <-body.closed:
		default:
			t.Error("did not close the Docker body to interrupt the next read")
		}
		select {
		case <-result:
			close(body.release)
			t.Fatal("returned with the Docker demultiplexer still reading")
		default:
		}
		close(body.release)
		if err := <-result; err != context.Canceled {
			t.Fatalf("delivery error = %v, want context cancellation", err)
		}
	})
}
