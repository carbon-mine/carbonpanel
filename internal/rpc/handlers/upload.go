// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.


package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/platform/upload"
	"carbonmine.dev/panel/internal/rbac"
)

// requestUploadOwnerID returns the authenticated principal attached by the
// shared policy check. Handlers that consume an upload session use it to bind
// the session to its creator.
func requestUploadOwnerID(r *http.Request) string {
	if user := auth.GetUserFromContext(r.Context()); user != nil {
		return user.ID
	}
	return ""
}

type uploadStreamResponse struct {
	SessionID     string `json:"session_id"`
	BytesReceived int64  `json:"bytes_received"`
	Completed     bool   `json:"completed"`
	// TempPath is intentionally never populated: see the completion
	// handler below. Kept in the struct so the JSON contract is unchanged.
	TempPath string `json:"temp_path,omitempty"`
}

// NewUploadStreamHandler creates an HTTP handler for streaming file uploads.
//
//	PUT /api/v1/upload/{sessionId}
//	Headers:
//	  Authorization: Bearer <token>
//	  Content-Type: application/octet-stream
//	  X-Upload-Offset: <byte offset for resume> (optional, default 0)
//	Body: raw file bytes (or file slice for resume)
func NewUploadStreamHandler(uploadManager *upload.Manager, authManager *auth.Manager, enforcer *rbac.Enforcer, log *logger.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Extract session ID from path
		sessionID := strings.TrimPrefix(r.URL.Path, "/api/v1/upload/")
		if sessionID == "" || strings.Contains(sessionID, "/") {
			http.Error(w, "invalid session_id", http.StatusBadRequest)
			return
		}

		// Authenticate and authorize through the shared fail-closed policy.
		// A missing enforcer must never turn a streaming upload into an
		// unauthenticated write endpoint.
		user, err := requireRequestObjectUser(r, authManager, enforcer, rbac.ResourceUploads, rbac.ActionCreate, "*")
		if err != nil {
			writePolicyError(w, err)
			return
		}
		ownerID := ""
		if user != nil {
			ownerID = user.ID
		}

		// Parse resume offset
		offset := int64(0)
		if offsetStr := r.Header.Get("X-Upload-Offset"); offsetStr != "" {
			offset, err = strconv.ParseInt(offsetStr, 10, 64)
			if err != nil || offset < 0 {
				http.Error(w, "invalid X-Upload-Offset", http.StatusBadRequest)
				return
			}
		}

		// Extend server read/write timeout
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(time.Now().Add(30 * time.Minute)); err != nil {
			log.Warn("Failed to set read deadline: %v", err)
		}
		if err := rc.SetWriteDeadline(time.Now().Add(30 * time.Minute)); err != nil {
			log.Warn("Failed to set write deadline: %v", err)
		}

		// Stream request body into the upload session file
		bytesWritten, completed, err := uploadManager.WriteStreamFor(sessionID, ownerID, r.Body, offset)
		if err != nil {
			if errors.Is(err, upload.ErrOwnerMismatch) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			log.Error("Stream upload error for session %s: %v", sessionID, err)
			resp := uploadStreamResponse{
				SessionID:     sessionID,
				BytesReceived: offset + bytesWritten,
				Completed:     false,
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(resp)
			return
		}

		resp := uploadStreamResponse{
			SessionID:     sessionID,
			BytesReceived: offset + bytesWritten,
			Completed:     completed,
		}

		// Deliberately NOT returning the server-local temp path to the client.
		// It disclosed the host filesystem layout (data dir, temp dir naming,
		// the user the process runs as) to any caller holding uploads:create,
		// which materially assists the path-traversal and bind-mount work.
		// The path is logged server-side instead; clients that legitimately
		// need the file should go through the file API, which is itself
		// path-confined.

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	})
}
