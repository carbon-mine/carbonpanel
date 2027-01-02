// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/moby/moby/client"
)

type stalledShutdownTransport struct {
	requests []string
	stalls   []time.Duration
}

func (s *stalledShutdownTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())
	start := time.Now()
	<-r.Context().Done()
	s.stalls = append(s.stalls, time.Since(start))
	return nil, r.Context().Err()
}

func TestStopContainerForShutdownStalledDaemon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := &stalledShutdownTransport{}
		sdk, err := client.New(client.WithAPIVersion("1.45"), client.WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sdk.Close() }()
		cli := &Client{docker: sdk}
		// Admit a stop at the very end of the scan. Stall RCON, Docker stop
		// and the final inspection all the way to their respective deadlines.
		scan, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err = cli.StopContainerForShutdown(scan, "managed")
		if !errors.Is(err, context.DeadlineExceeded) || scan.Err() == nil {
			t.Errorf("stalled stop = %v, scan = %v", err, scan.Err())
		}
		want := []string{"POST /v1.45/containers/managed/exec", "POST /v1.45/containers/managed/stop?t=60", "GET /v1.45/containers/managed/json"}
		if !slices.Equal(transport.requests, want) {
			t.Errorf("requests = %v, want %v", transport.requests, want)
		}
		windows := []time.Duration{5 * time.Second, DefaultStopWindow + defaultAPITimeout, defaultAPITimeout}
		if !slices.Equal(transport.stalls, windows) {
			t.Errorf("stalls = %v, want %v", transport.stalls, windows)
		}
	})
}
