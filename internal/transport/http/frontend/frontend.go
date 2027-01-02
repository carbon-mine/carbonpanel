// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

// Package frontend serves the embedded SvelteKit console and its SPA fallback.
package frontend

import (
	"net/http"
	"net/url"
	"path"
	"strings"

	web "carbonmine.dev/panel/web"
)

// New returns the SPA handler backed by the embedded console build. ok is false
// when no build is available, in which case the panel runs API-only.
func New() (handler http.Handler, ok bool) {
	buildFS, err := web.BuildFS()
	if err != nil {
		return nil, false
	}
	return NewHandler(http.FS(buildFS)), true
}

// NewHandler returns an HTTP handler that serves files from fs and falls back
// to index.html for client-side routes. Backend namespaces are refused instead
// of being answered with the SPA shell.
func NewHandler(fs http.FileSystem) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only serve the frontend for client-side routes, never backend paths.
		if isBackendPath(r.URL.Path) {
			http.NotFound(w, r)
			return
		}

		// Confine the requested asset path strictly within the frontend root.
		assetPath, ok := safeFrontendAssetPath(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}

		file, err := fs.Open(assetPath)
		if err == nil {
			defer func() { _ = file.Close() }()
			if stat, statErr := file.Stat(); statErr == nil && !stat.IsDir() {
				setFrontendCacheHeaders(w, assetPath)
				http.ServeContent(w, r, assetPath, stat.ModTime(), file)
				return
			}
		}

		// Serve index.html for client-side routing.
		indexFile, err := fs.Open("/index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = indexFile.Close() }()

		stat, err := indexFile.Stat()
		if err != nil || stat.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "/index.html", stat.ModTime(), indexFile)
	})
}

// safeFrontendAssetPath normalizes a request URL path to a rooted,
// slash-separated asset path suitable for http.FileSystem.Open, rejecting
// traversal segments, backslashes, and NUL bytes.
func safeFrontendAssetPath(rawPath string) (string, bool) {
	if rawPath == "" {
		return "/index.html", true
	}
	if strings.ContainsRune(rawPath, 0) || strings.ContainsRune(rawPath, '\\') {
		return "", false
	}
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == ".." {
			return "", false
		}
	}
	cleaned := path.Clean("/" + rawPath)
	if cleaned == "/" {
		return "/index.html", true
	}
	if !strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == ".." {
			return "", false
		}
	}
	return cleaned, true
}

// setFrontendCacheHeaders prevents browsers from running a stale bundle
// after a panel upgrade: hashed SvelteKit assets are immutable, HTML entry
// points must always revalidate.
func setFrontendCacheHeaders(w http.ResponseWriter, path string) {
	if strings.HasPrefix(path, "/_app/immutable/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		return
	}
	if strings.HasSuffix(path, ".html") {
		w.Header().Set("Cache-Control", "no-cache")
	}
}

// isConnectPath reports whether a path belongs to a Connect RPC, gRPC
// reflection or Connect protocol namespace.
func isConnectPath(path string) bool {
	// Connect paths start with service names
	connectPrefixes := []string{
		"/carbonpanel.v1.",
		"/grpc.reflection.",
		"/connect.",
	}

	for _, prefix := range connectPrefixes {
		if len(path) > len(prefix) && path[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// backendPrefixes are the HTTP namespaces mounted before the frontend
// catch-all. An unknown path beneath one of them must fail closed instead of
// falling back to the SPA shell.
var backendPrefixes = []string{
	"/api",
	"/ws",
	"/rpc",
	"/connect",
	"/grpc",
	"/healthz",
	"/readyz",
	"/health",
	"/metrics",
	"/openapi",
	"/world-view",
	"/carbonpanel",
}

// isBackendPath reports whether rawPath belongs to a backend namespace. The
// path is normalized before matching so encoded, backslash-separated, authority
// style, or case-variant API paths cannot reach the SPA fallback.
func isBackendPath(rawPath string) bool {
	if isConnectPath(rawPath) {
		return true
	}
	candidate, ok := normalizeRequestPath(rawPath)
	if !ok {
		return true
	}
	lower := strings.ToLower(candidate)
	for _, prefix := range backendPrefixes {
		if lower == prefix || strings.HasPrefix(lower, prefix+"/") || strings.HasPrefix(lower, prefix+".") {
			return true
		}
	}
	return false
}

// normalizeRequestPath decodes and normalizes a request path for backend
// prefix checks. Repeated percent-encoding and backslashes cannot hide a
// reserved prefix; ambiguous encodings fail closed.
func normalizeRequestPath(rawPath string) (string, bool) {
	current := rawPath
	stable := false
	for round := 0; round < 4; round++ {
		separated := strings.ReplaceAll(current, "\\", "/")
		decoded, err := url.PathUnescape(separated)
		if err != nil {
			return "", false
		}
		if strings.ContainsRune(decoded, 0) {
			return "", false
		}
		if decoded == current {
			stable = true
			break
		}
		current = decoded
	}
	if !stable {
		return "", false
	}
	collapsed := "/" + strings.TrimLeft(current, "/")
	if collapsed != "/" {
		collapsed = path.Clean(collapsed)
	}
	return collapsed, true
}
