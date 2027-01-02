// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

// Package httptransport mounts prebuilt handlers without owning their lifetime.
package httptransport

import "net/http"

// Mux is also implemented by route recorders used in conformance checks.
type Mux interface {
	Handle(pattern string, handler http.Handler)
}

type route struct {
	pattern string
	handler http.Handler
}

// Routes is assembled once, then mounted in order on each fresh mux.
// Mounting never constructs services or calls their startup hooks.
type Routes struct {
	entries []route
}

func (r *Routes) Handle(pattern string, handler http.Handler) {
	r.entries = append(r.entries, route{pattern, handler})
}

func (r *Routes) HandleFunc(pattern string, handler http.HandlerFunc) {
	r.Handle(pattern, handler)
}

func (r *Routes) Mount(mux Mux) {
	for _, entry := range r.entries {
		mux.Handle(entry.pattern, entry.handler)
	}
}
