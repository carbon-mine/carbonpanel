// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.


package services

import (
	"context"
	"errors"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/config"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/platform/upload"
	"connectrpc.com/connect"
)

// Compile-time check that UploadService implements the interface
var _ carbonpanelv1connect.UploadServiceHandler = (*UploadService)(nil)

// UploadService implements the Upload service
type UploadService struct {
	manager *upload.Manager
	cfg     *config.Config
	log     *logger.Logger
}

// uploadOwnerID returns the authenticated principal when the caller has a real
// user context. Internal callers without one keep the legacy unowned behavior;
// production RPCs are authenticated by the interceptor before reaching here.
func uploadOwnerID(ctx context.Context) string {
	if user := auth.GetUserFromContext(ctx); user != nil {
		return user.ID
	}
	return ""
}

func ownerMismatchError(err error) *connect.Error {
	if errors.Is(err, upload.ErrOwnerMismatch) {
		return connect.NewError(connect.CodePermissionDenied, errors.New("upload session belongs to another user"))
	}
	return nil
}

// NewUploadService creates a new upload service
func NewUploadService(manager *upload.Manager, cfg *config.Config, log *logger.Logger) *UploadService {
	return &UploadService{
		manager: manager,
		cfg:     cfg,
		log:     log,
	}
}

// InitUpload creates a new upload session
func (s *UploadService) InitUpload(ctx context.Context, req *connect.Request[v1.InitUploadRequest]) (*connect.Response[v1.InitUploadResponse], error) {
	msg := req.Msg

	if msg.Filename == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("filename is required"))
	}

	if msg.TotalSize <= 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("total_size must be positive"))
	}

	chunkSize := msg.ChunkSize // Client override of chunk size
	if chunkSize > int32(s.cfg.Upload.MaxChunkSize) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("max chunk size exceeded by client override during init session"))
	}

	if chunkSize <= 0 {
		chunkSize = int32(s.cfg.Upload.DefaultChunkSize) // Set to server default
	}

	session, err := s.manager.InitSessionFor(msg.Filename, msg.TotalSize, chunkSize, uploadOwnerID(ctx))
	if err != nil {
		if errors.Is(err, upload.ErrFileTooLarge) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("file exceeds maximum allowed size"))
		}
		s.log.Error("Failed to init upload session: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to initialize upload session"))
	}

	return connect.NewResponse(&v1.InitUploadResponse{
		SessionId:   session.ID,
		TotalChunks: session.TotalChunks,
	}), nil
}

// GetUploadStatus returns the status of an upload session
func (s *UploadService) GetUploadStatus(ctx context.Context, req *connect.Request[v1.GetUploadStatusRequest]) (*connect.Response[v1.GetUploadStatusResponse], error) {
	msg := req.Msg

	if msg.SessionId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("session_id is required"))
	}

	ownerID := uploadOwnerID(ctx)
	bytesReceived, totalBytes, chunksReceived, totalChunks, completed, tempPath, err := s.manager.GetSessionStatusFor(msg.SessionId, ownerID)
	if err != nil {
		if denied := ownerMismatchError(err); denied != nil {
			return nil, denied
		}
		if errors.Is(err, upload.ErrSessionNotFound) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("upload session not found"))
		}
		if errors.Is(err, upload.ErrSessionExpired) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("upload session expired"))
		}
		s.log.Error("Failed to get upload status: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to get upload status"))
	}

	missing, err := s.manager.GetMissingChunksFor(msg.SessionId, ownerID)
	if err != nil {
		missing = nil // Ignore error for missing chunks
	}

	return connect.NewResponse(&v1.GetUploadStatusResponse{
		SessionId:      msg.SessionId,
		BytesReceived:  bytesReceived,
		TotalBytes:     totalBytes,
		ChunksReceived: chunksReceived,
		TotalChunks:    totalChunks,
		MissingChunks:  missing,
		Completed:      completed,
		TempPath:       tempPath,
	}), nil
}

// UploadChunk uploads a single chunk
func (s *UploadService) UploadChunk(ctx context.Context, req *connect.Request[v1.UploadChunkRequest]) (*connect.Response[v1.UploadChunkResponse], error) {
	msg := req.Msg

	if msg.SessionId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("session_id is required"))
	}

	if len(msg.Data) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("chunk data is required"))
	}

	ownerID := uploadOwnerID(ctx)
	completed, err := s.manager.WriteChunkFor(msg.SessionId, ownerID, msg.ChunkIndex, msg.Data)
	if err != nil {
		if denied := ownerMismatchError(err); denied != nil {
			return nil, denied
		}
		if errors.Is(err, upload.ErrSessionNotFound) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("upload session not found"))
		}
		if errors.Is(err, upload.ErrSessionExpired) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("upload session expired"))
		}
		if errors.Is(err, upload.ErrSessionCompleted) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("upload already completed"))
		}
		if errors.Is(err, upload.ErrInvalidChunk) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid chunk index"))
		}
		s.log.Error("Failed to write chunk: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to write chunk"))
	}

	// Get updated session status
	bytesReceived, _, chunksReceived, _, _, tempPath, _ := s.manager.GetSessionStatusFor(msg.SessionId, ownerID)

	return connect.NewResponse(&v1.UploadChunkResponse{
		SessionId:      msg.SessionId,
		BytesReceived:  bytesReceived,
		ChunksReceived: chunksReceived,
		Completed:      completed,
		TempPath:       tempPath,
	}), nil
}

// CancelUpload cancels an upload session and cleans up
func (s *UploadService) CancelUpload(ctx context.Context, req *connect.Request[v1.CancelUploadRequest]) (*connect.Response[v1.CancelUploadResponse], error) {
	msg := req.Msg

	if msg.SessionId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("session_id is required"))
	}

	err := s.manager.CancelFor(msg.SessionId, uploadOwnerID(ctx))
	if err != nil {
		if denied := ownerMismatchError(err); denied != nil {
			return nil, denied
		}
		if errors.Is(err, upload.ErrSessionNotFound) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("upload session not found"))
		}
		s.log.Error("Failed to cancel upload: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to cancel upload"))
	}

	return connect.NewResponse(&v1.CancelUploadResponse{}), nil
}

// GetManager returns the upload manager (for use by other services)
func (s *UploadService) GetManager() *upload.Manager {
	return s.manager
}
