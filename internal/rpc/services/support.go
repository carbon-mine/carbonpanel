// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/health"
	"carbonmine.dev/panel/internal/metrics"
	"carbonmine.dev/panel/internal/operation"
	"carbonmine.dev/panel/internal/platform/logger"
	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Compile-time check that SupportService implements the interface
var _ carbonpanelv1connect.SupportServiceHandler = (*SupportService)(nil)

// SupportService implements the Support service
type SupportService struct {
	store   *storage.Store
	docker  *docker.Client
	config  *config.Config
	log     *logger.Logger
	metrics *metrics.Collector
	// Store generated bundles temporarily. Guarded by bundlesMu: take the
	// write lock for mutations, the read lock for lookups. Never hold the
	// mutex across I/O — snapshot what is needed under the lock, then do
	// the slow work (file reads, archive generation) unlocked.
	bundlesMu sync.RWMutex
	bundles   map[string]*BundleInfo
}

// bundleTTL is how long a generated bundle is kept before it becomes
// eligible for eviction. Expired bundles are evicted opportunistically on
// the Generate/Download paths (see evictExpiredBundlesLocked) so no
// per-bundle sleeper goroutine — and no background janitor goroutine that
// would ignore shutdown — is needed.
const bundleTTL = time.Hour

// BundleInfo stores information about a generated bundle
type BundleInfo struct {
	ID        string
	Filename  string
	Path      string
	Size      int64
	CreatedAt time.Time
}

// UploadUserInfo contains user-provided contact and issue information
type UploadUserInfo struct {
	DiscordUsername  string
	Email            string
	GithubUsername   string
	IssueDescription string
	StepsToReproduce string
}

// NewSupportService creates a new support service
func NewSupportService(store *storage.Store, docker *docker.Client, config *config.Config, log *logger.Logger) *SupportService {
	return &SupportService{
		store:   store,
		docker:  docker,
		config:  config,
		log:     log,
		bundles: make(map[string]*BundleInfo),
	}
}

// SetMetricsCollector supplies already-collected SLP/RCON timestamps so a
// bundle can mark stale observations without probing the game itself.
func (s *SupportService) SetMetricsCollector(c *metrics.Collector) {
	s.metrics = c
}

// GenerateSupportBundle generates a support bundle
func (s *SupportService) GenerateSupportBundle(ctx context.Context, req *connect.Request[v1.GenerateSupportBundleRequest]) (*connect.Response[v1.GenerateSupportBundleResponse], error) {
	msg := req.Msg

	// Default all options to true if not specified.
	includeLogs, includeConfigs, includeSystemInfo := supportBundleSelection(
		msg.IncludeLogs, msg.IncludeConfigs, msg.IncludeSystemInfo)

	s.log.Info("Generating support bundle (logs=%v, configs=%v, system=%v)", includeLogs, includeConfigs, includeSystemInfo)

	// Create temporary directory for bundle
	tempDir := filepath.Join(s.config.Storage.TempDir, fmt.Sprintf("support-bundle-%d", time.Now().Unix()))
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		s.log.Error("Failed to create temp directory: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to create temp directory"))
	}
	defer os.RemoveAll(tempDir) // Clean up temp directory when done

	// Prepare bundle file path
	bundleID := uuid.New().String()
	bundleFileName := fmt.Sprintf("carbon-panel-support-%s.tar.gz", time.Now().Format("20060102-150405"))
	bundlePath := filepath.Join(s.config.Storage.TempDir, bundleFileName)

	// Create the tar.gz file
	bundleFile, err := os.Create(bundlePath)
	if err != nil {
		s.log.Error("Failed to create bundle file: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to create bundle file"))
	}
	defer bundleFile.Close()

	// Create gzip writer
	gzipWriter := gzip.NewWriter(bundleFile)
	defer gzipWriter.Close()

	// Create tar writer
	tarWriter := tar.NewWriter(gzipWriter)
	defer tarWriter.Close()

	// 1. Add logs to bundle if requested
	if includeLogs {
		if err := s.addLogsToBundle(ctx, tarWriter, msg.ServerIds); err != nil {
			s.log.Error("Failed to add logs to bundle: %v", err)
			// Continue without failing the entire bundle
			s.log.Warn("Continuing without logs")
		}
	}

	// 2. Add database/configs to bundle if requested
	if includeConfigs {
		if err := s.addDatabaseToBundle(tarWriter); err != nil {
			s.log.Error("Failed to add database to bundle: %v", err)
			// Continue without failing
			s.log.Warn("Continuing without database")
		}

		// Add server configurations
		if err := s.addServerConfigsToBundle(ctx, tarWriter, msg.ServerIds); err != nil {
			s.log.Error("Failed to add server configs: %v", err)
			s.log.Warn("Continuing without server configs")
		}
	}

	// 3. Add system information if requested
	if includeSystemInfo {
		if err := s.addSystemInfoToBundle(ctx, tarWriter); err != nil {
			s.log.Error("Failed to add system info to bundle: %v", err)
			// Don't fail the entire bundle if system info fails
			s.log.Warn("Continuing without system info")
		}
	}

	// Journal projection and last-good observations are always attached: they
	// are the evidence ordinary operators can collect without a Docker socket.
	s.addDiagnosticEvidence(ctx, tarWriter)

	// Close writers to flush all data
	tarWriter.Close()
	gzipWriter.Close()
	bundleFile.Close()

	// Get file size
	fileInfo, err := os.Stat(bundlePath)
	if err != nil {
		s.log.Error("Failed to stat bundle file: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to get bundle info"))
	}

	// Store bundle info for download. The archive I/O above is already done,
	// so only the map insert happens under the write lock. Expired bundles
	// are evicted here instead of via one sleeper goroutine per bundle.
	bundleInfo := &BundleInfo{
		ID:        bundleID,
		Filename:  bundleFileName,
		Path:      bundlePath,
		Size:      fileInfo.Size(),
		CreatedAt: time.Now(),
	}
	s.storeBundle(bundleInfo)

	return connect.NewResponse(&v1.GenerateSupportBundleResponse{
		BundleId:  bundleID,
		Filename:  bundleFileName,
		Size:      fileInfo.Size(),
		CreatedAt: timestamppb.New(bundleInfo.CreatedAt),
		Message:   "Support bundle created successfully",
	}), nil
}

// DownloadSupportBundle downloads a support bundle
func (s *SupportService) DownloadSupportBundle(ctx context.Context, req *connect.Request[v1.DownloadSupportBundleRequest]) (*connect.Response[v1.DownloadSupportBundleResponse], error) {
	// Snapshot what is needed under the read lock; the file read below
	// must not hold the mutex.
	bundleInfo, ok := s.loadBundle(req.Msg.BundleId)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("bundle not found or expired"))
	}

	// Read the bundle file
	bundleData, err := os.ReadFile(bundleInfo.Path)
	if err != nil {
		s.log.Error("Failed to read bundle file: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to read bundle"))
	}

	// Clean up the bundle after download. Synchronous: removing one file
	// and one map entry is fast, and it avoids a fire-and-forget goroutine.
	s.cleanupBundle(req.Msg.BundleId)

	return connect.NewResponse(&v1.DownloadSupportBundleResponse{
		Content:  bundleData,
		Filename: bundleInfo.Filename,
		MimeType: "application/gzip",
	}), nil
}

// UploadSupportBundle generates and uploads a support bundle to the support server
func (s *SupportService) UploadSupportBundle(ctx context.Context, req *connect.Request[v1.UploadSupportBundleRequest]) (*connect.Response[v1.UploadSupportBundleResponse], error) {
	msg := req.Msg

	// Refuse rather than silently uploading a bundle (logs, database snapshot,
	// system info) to a hard-coded third party. Operators must opt in by
	// setting SUPPORT_BASE_URL.
	if s.getUploadSupportUrl() == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			errors.New("support upload is not configured; set SUPPORT_BASE_URL to the destination base URL"))
	}
	// Default all options to true if not specified.
	includeLogs, includeConfigs, includeSystemInfo := supportBundleSelection(
		msg.IncludeLogs, msg.IncludeConfigs, msg.IncludeSystemInfo)

	s.log.Info("Generating support bundle for upload (logs=%v, configs=%v, system=%v)", includeLogs, includeConfigs, includeSystemInfo)

	// Create temporary directory for bundle
	tempDir := filepath.Join(s.config.Storage.TempDir, fmt.Sprintf("support-bundle-%d", time.Now().Unix()))
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		s.log.Error("Failed to create temp directory: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to create temp directory"))
	}
	defer os.RemoveAll(tempDir) // Clean up temp directory when done

	// Prepare bundle file path
	bundleFileName := fmt.Sprintf("carbon-panel-support-%s.tar.gz", time.Now().Format("20060102-150405"))
	bundlePath := filepath.Join(s.config.Storage.TempDir, bundleFileName)

	// Create the tar.gz file
	bundleFile, err := os.Create(bundlePath)
	if err != nil {
		s.log.Error("Failed to create bundle file: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to create bundle file"))
	}
	defer bundleFile.Close()

	// Create gzip writer
	gzipWriter := gzip.NewWriter(bundleFile)
	defer gzipWriter.Close()

	// Create tar writer
	tarWriter := tar.NewWriter(gzipWriter)
	defer tarWriter.Close()

	// 1. Add logs to bundle if requested
	if includeLogs {
		if err := s.addLogsToBundle(ctx, tarWriter, msg.ServerIds); err != nil {
			s.log.Error("Failed to add logs to bundle: %v", err)
			// Continue without failing the entire bundle
			s.log.Warn("Continuing without logs")
		}
	}

	// 2. Add database/configs to bundle if requested
	if includeConfigs {
		if err := s.addDatabaseToBundle(tarWriter); err != nil {
			s.log.Error("Failed to add database to bundle: %v", err)
			// Continue without failing
			s.log.Warn("Continuing without database")
		}

		// Add server configurations
		if err := s.addServerConfigsToBundle(ctx, tarWriter, msg.ServerIds); err != nil {
			s.log.Error("Failed to add server configs: %v", err)
			s.log.Warn("Continuing without server configs")
		}
	}

	// 3. Add system information if requested
	if includeSystemInfo {
		if err := s.addSystemInfoToBundle(ctx, tarWriter); err != nil {
			s.log.Error("Failed to add system info to bundle: %v", err)
			// Don't fail the entire bundle if system info fails
			s.log.Warn("Continuing without system info")
		}
	}

	s.addDiagnosticEvidence(ctx, tarWriter)

	// Close writers to flush all data
	tarWriter.Close()
	gzipWriter.Close()
	bundleFile.Close()

	// Build user info for upload
	userInfo := &UploadUserInfo{
		DiscordUsername:  msg.DiscordUsername,
		Email:            msg.Email,
		GithubUsername:   msg.GithubUsername,
		IssueDescription: msg.IssueDescription,
		StepsToReproduce: msg.StepsToReproduce,
	}

	// Upload the bundle to support server
	referenceID, err := s.uploadBundleToServer(bundlePath, bundleFileName, userInfo)
	if err != nil {
		s.log.Error("Failed to upload support bundle: %v", err)
		// Clean up the bundle file
		os.Remove(bundlePath)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to upload support bundle: %v", err))
	}

	// Clean up the bundle file after successful upload
	os.Remove(bundlePath)

	return connect.NewResponse(&v1.UploadSupportBundleResponse{
		ReferenceId: referenceID,
		Message:     "Support bundle uploaded successfully",
		Success:     true,
	}), nil
}

// uploadBundleToServer uploads a bundle file to the support server
func (s *SupportService) uploadBundleToServer(bundlePath, fileName string, userInfo *UploadUserInfo) (string, error) {
	supportURL := s.getUploadSupportUrl()

	// Open the bundle file
	file, err := os.Open(bundlePath)
	if err != nil {
		return "", fmt.Errorf("failed to open bundle file: %w", err)
	}
	defer file.Close()

	// Get file info
	fileInfo, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("failed to stat bundle file: %w", err)
	}

	// Create multipart form
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// Add file field
	part, err := writer.CreateFormFile("bundle", fileName)
	if err != nil {
		return "", fmt.Errorf("failed to create form file: %w", err)
	}

	// Copy file content
	if _, err := io.Copy(part, file); err != nil {
		return "", fmt.Errorf("failed to copy file content: %w", err)
	}

	// Add metadata fields
	writer.WriteField("timestamp", time.Now().Format(time.RFC3339))
	writer.WriteField("size", fmt.Sprintf("%d", fileInfo.Size()))

	// Add user-provided contact and issue information
	if userInfo != nil {
		if userInfo.DiscordUsername != "" {
			writer.WriteField("discord_username", userInfo.DiscordUsername)
		}
		if userInfo.Email != "" {
			writer.WriteField("email", userInfo.Email)
		}
		if userInfo.GithubUsername != "" {
			writer.WriteField("github_username", userInfo.GithubUsername)
		}
		if userInfo.IssueDescription != "" {
			writer.WriteField("issue_description", userInfo.IssueDescription)
		}
		if userInfo.StepsToReproduce != "" {
			writer.WriteField("steps_to_reproduce", userInfo.StepsToReproduce)
		}
	}

	// Close multipart writer
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("failed to close multipart writer: %w", err)
	}

	// Create request
	req, err := http.NewRequest(http.MethodPost, supportURL, body)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())

	// Send request
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to upload bundle: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upload failed with status: %d", resp.StatusCode)
	}

	var uploadResp struct {
		URL         string `json:"url"`
		Message     string `json:"message"`
		ReferenceID string `json:"reference_id"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&uploadResp); err != nil {
		// If we can't decode the response, just return the support URL
		return supportURL, nil
	}

	// Return the reference ID if provided
	if uploadResp.ReferenceID != "" {
		return uploadResp.ReferenceID, nil
	}

	return uploadResp.URL, nil
}

// supportBundleSelection applies the documented default: when the caller
// specifies none of the include flags, include everything. Without this a
// no-argument request produced an empty (29 byte) archive.
func supportBundleSelection(logs, configs, system bool) (bool, bool, bool) {
	if !logs && !configs && !system {
		return true, true, true
	}
	return logs, configs, system
}

// Helper method to get the support server URL. It returns "" when
// SUPPORT_BASE_URL is not configured so callers never silently POST a bundle
// (which can contain logs and configuration) to a third party.
func (s *SupportService) getSupportUrl() string {
	return strings.TrimRight(os.Getenv("SUPPORT_BASE_URL"), "/")
}

// Helper method to get the upload support URL
func (s *SupportService) getUploadSupportUrl() string {
	base := s.getSupportUrl()
	if base == "" {
		return ""
	}
	return base + "/api/v1/uploads"
}

// storeBundle inserts a bundle and opportunistically evicts bundles older
// than bundleTTL. Callers must not hold bundlesMu.
func (s *SupportService) storeBundle(info *BundleInfo) {
	s.bundlesMu.Lock()
	defer s.bundlesMu.Unlock()
	s.bundles[info.ID] = info
	s.evictExpiredBundlesLocked(time.Now())
}

// loadBundle returns a copy of the bundle entry. Callers must not hold
// bundlesMu. The copy keeps callers from mutating map state and lets them
// do file I/O without holding the lock.
func (s *SupportService) loadBundle(bundleID string) (BundleInfo, bool) {
	s.bundlesMu.RLock()
	defer s.bundlesMu.RUnlock()
	info, ok := s.bundles[bundleID]
	if !ok {
		return BundleInfo{}, false
	}
	return *info, true
}

// evictExpiredBundlesLocked removes bundles older than bundleTTL.
// Callers must hold bundlesMu for writing. File removal is best-effort:
// the path was captured from the map entry while holding the lock.
func (s *SupportService) evictExpiredBundlesLocked(now time.Time) {
	for id, info := range s.bundles {
		if now.Sub(info.CreatedAt) > bundleTTL {
			delete(s.bundles, id)
			// Best-effort file removal; the path was captured from the map
			// entry while holding the lock.
			if err := os.Remove(info.Path); err != nil && !os.IsNotExist(err) && s.log != nil {
				s.log.Warn("Failed to remove expired support bundle %s: %v", id, err)
			}
			if s.log != nil {
				s.log.Debug("Evicted expired support bundle %s", id)
			}
		}
	}
}

// cleanupBundle removes a bundle from memory and disk
func (s *SupportService) cleanupBundle(bundleID string) {
	s.bundlesMu.Lock()
	bundleInfo, exists := s.bundles[bundleID]
	if exists {
		delete(s.bundles, bundleID)
	}
	s.bundlesMu.Unlock()

	if exists {
		// File I/O happens without holding the mutex.
		if err := os.Remove(bundleInfo.Path); err != nil && !os.IsNotExist(err) && s.log != nil {
			s.log.Warn("Failed to remove support bundle %s: %v", bundleID, err)
		}
		if s.log != nil {
			s.log.Debug("Cleaned up support bundle %s", bundleID)
		}
	}
}

// addLogsToBundle adds logs to the tar archive
func (s *SupportService) addLogsToBundle(ctx context.Context, tarWriter *tar.Writer, serverIDs []string) error {
	// Get recent logs from memory buffer
	recentLogs := s.log.GetRecentLogs()
	recentLogsContent := strings.Join(recentLogs, "\n")

	// Add recent logs
	header := &tar.Header{
		Name:    "logs/recent-logs.txt",
		Size:    int64(len(recentLogsContent)),
		Mode:    0644,
		ModTime: time.Now(),
	}

	if err := tarWriter.WriteHeader(header); err != nil {
		return fmt.Errorf("failed to write recent logs header: %w", err)
	}

	if _, err := tarWriter.Write([]byte(recentLogsContent)); err != nil {
		return fmt.Errorf("failed to write recent logs content: %w", err)
	}

	// Add log file if it exists
	logFilePath := s.log.GetLogFilePath()
	if logFilePath != "" && fileExists(logFilePath) {
		if err := addFileToTar(tarWriter, logFilePath, "logs/carbon-panel.log"); err != nil {
			return fmt.Errorf("failed to add log file: %w", err)
		}
	}

	// Add any rotated log files
	if logFilePath != "" {
		logDir := filepath.Dir(logFilePath)
		if logDir != "" && logDir != "." {
			files, _ := os.ReadDir(logDir)
			for _, file := range files {
				if strings.HasPrefix(file.Name(), "carbon-panel") && strings.Contains(file.Name(), ".log") {
					fullPath := filepath.Join(logDir, file.Name())
					if err := addFileToTar(tarWriter, fullPath, filepath.Join("logs", file.Name())); err != nil {
						s.log.Warn("Failed to add log file %s: %v", file.Name(), err)
					}
				}
			}
		}
	}

	// Add server-specific logs if requested
	if len(serverIDs) > 0 {
		for _, serverID := range serverIDs {
			server, err := s.store.GetServer(ctx, serverID)
			if err != nil {
				s.log.Warn("Failed to get server %s for logs: %v", serverID, err)
				continue
			}

			// Add server's latest.log if it exists
			root, rootErr := dataRootFor(ctx, s.store, server, false)
			if rootErr != nil {
				s.log.Warn("Skipping logs for %s: %v", server.Name, rootErr)
				continue
			}
			latestLogPath := filepath.Join(root, "logs", "latest.log")
			if fileExists(latestLogPath) {
				targetPath := fmt.Sprintf("servers/%s/latest.log", server.Name)
				if err := addFileToTar(tarWriter, latestLogPath, targetPath); err != nil {
					s.log.Warn("Failed to add server log for %s: %v", server.Name, err)
				}
			}
		}
	}

	return nil
}

// addDatabaseToBundle adds the database to the tar archive
func (s *SupportService) addDatabaseToBundle(tarWriter *tar.Writer) error {
	dbPath := s.config.Database.Path

	if !fileExists(dbPath) {
		return fmt.Errorf("database file not found at %s", dbPath)
	}

	// Copy database file to tar
	return addFileToTar(tarWriter, dbPath, "database/carbon-panel.db")
}

// addServerConfigsToBundle adds server configuration files to the bundle
func (s *SupportService) addServerConfigsToBundle(ctx context.Context, tarWriter *tar.Writer, serverIDs []string) error {
	var servers []*storage.Server
	var err error

	if len(serverIDs) > 0 {
		// Get specific servers
		for _, id := range serverIDs {
			server, err := s.store.GetServer(ctx, id)
			if err == nil {
				servers = append(servers, server)
			}
		}
	} else {
		// Get all servers
		servers, err = s.store.ListServers(ctx)
		if err != nil {
			return fmt.Errorf("failed to list servers: %w", err)
		}
	}

	// Add each server's configuration
	for _, server := range servers {
		// Get server config from database
		serverConfig, err := s.store.GetServerConfig(ctx, server.ID)
		if err != nil {
			s.log.Warn("Failed to get config for server %s: %v", server.Name, err)
			continue
		}

		// Marshal server config to JSON
		configData, err := json.MarshalIndent(serverConfig, "", "  ")
		if err != nil {
			s.log.Warn("Failed to marshal config for server %s: %v", server.Name, err)
			continue
		}

		// Add to tar
		header := &tar.Header{
			Name:    fmt.Sprintf("configs/servers/%s_config.json", server.Name),
			Size:    int64(len(configData)),
			Mode:    0644,
			ModTime: time.Now(),
		}

		if err := tarWriter.WriteHeader(header); err != nil {
			return fmt.Errorf("failed to write config header for %s: %w", server.Name, err)
		}

		if _, err := tarWriter.Write(configData); err != nil {
			return fmt.Errorf("failed to write config content for %s: %w", server.Name, err)
		}

		// Also add server.properties if it exists
		root, rootErr := dataRootFor(ctx, s.store, server, false)
		if rootErr != nil {
			s.log.Warn("Skipping server.properties for %s: %v", server.Name, rootErr)
			continue
		}
		serverPropsPath := filepath.Join(root, "server.properties")
		if fileExists(serverPropsPath) {
			targetPath := fmt.Sprintf("configs/servers/%s_server.properties", server.Name)
			if err := addFileToTar(tarWriter, serverPropsPath, targetPath); err != nil {
				s.log.Warn("Failed to add server.properties for %s: %v", server.Name, err)
			}
		}
	}

	return nil
}

// addSystemInfoToBundle adds system and configuration information to bundle
func (s *SupportService) addSystemInfoToBundle(ctx context.Context, tarWriter *tar.Writer) error {
	servers, _ := s.store.ListServers(ctx)

	// Collect Docker information if available
	var dockerInfo *v1.DockerInfo
	if s.docker != nil {
		// Get Docker version and info
		dockerClient := s.docker.GetDockerClient()
		if dockerClient != nil {
			infoResult, err := dockerClient.Info(ctx, client.InfoOptions{})
			if err == nil {
				info := infoResult.Info
				dockerInfo = &v1.DockerInfo{
					Version:     info.ServerVersion,
					Containers:  int32(info.Containers),
					Images:      int32(info.Images),
					MemoryLimit: info.MemTotal,
					Cpus:        int32(info.NCPU),
				}
			}
		}
	}

	// Build config info
	configInfo := &v1.ConfigInfo{
		StorageDir:     s.config.Storage.DataDir,
		TempDir:        s.config.Storage.TempDir,
		DatabasePath:   s.config.Database.Path,
		ProxyEnabled:   s.config.Proxy.Enabled,
		ProxyPorts:     toInt32Slice(s.config.Proxy.ListenPorts),
		ServerHost:     s.config.Server.Host,
		ServerPort:     s.config.Server.Port,
		LoggingEnabled: s.config.Logging.Enabled,
		LogFilePath:    s.config.Logging.FilePath,
		LogMaxSize:     int32(s.config.Logging.MaxSize),
	}

	// Build proxy config if enabled
	var proxyConfigInfo *v1.ProxyConfigInfo
	if s.config.Proxy.Enabled {
		proxyConfig, _, err := s.store.GetProxyConfig(ctx)
		if err == nil {
			proxyConfigInfo = &v1.ProxyConfigInfo{
				Enabled: proxyConfig.Enabled,
				BaseUrl: proxyConfig.BaseURL,
			}

			// Get proxy listeners
			listeners, err := s.store.GetProxyListeners(ctx)
			if err == nil {
				for _, listener := range listeners {
					proxyConfigInfo.Listeners = append(proxyConfigInfo.Listeners, &v1.ProxyListenerInfo{
						Name:      listener.Name,
						Port:      int32(listener.Port),
						Enabled:   listener.Enabled,
						IsDefault: listener.IsDefault,
					})
				}
			}
		}
	}

	// Build server summaries
	serverSummaries := make([]*v1.ServerSummary, 0, len(servers))
	for _, server := range servers {
		serverSummaries = append(serverSummaries, &v1.ServerSummary{
			Id:          server.ID,
			Name:        server.Name,
			ModLoader:   string(server.ModLoader),
			McVersion:   server.MCVersion,
			Status:      string(server.Status),
			Port:        int32(server.Port),
			Memory:      int32(server.Memory),
			AutoStart:   server.AutoStart,
			DockerImage: server.DockerImage,
		})
	}

	// Build the complete system info
	systemInfo := &v1.SystemInfo{
		Timestamp:   time.Now().Format(time.RFC3339),
		Version:     getVersionInfo(),
		ServerCount: int32(len(servers)),
		Config:      configInfo,
		Docker:      dockerInfo,
		ProxyConfig: proxyConfigInfo,
		Servers:     serverSummaries,
	}

	jsonData, err := json.MarshalIndent(systemInfo, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal system info: %w", err)
	}

	header := &tar.Header{
		Name:    "system-info.json",
		Size:    int64(len(jsonData)),
		Mode:    0644,
		ModTime: time.Now(),
	}

	if err := tarWriter.WriteHeader(header); err != nil {
		return fmt.Errorf("failed to write system info header: %w", err)
	}

	if _, err := tarWriter.Write(jsonData); err != nil {
		return fmt.Errorf("failed to write system info content: %w", err)
	}

	return nil
}

// operationBundle is the operations.json payload: the projected journal with
// the outcome of every recorded mutation and the safe next step.
type operationBundle struct {
	Timestamp  string           `json:"timestamp"`
	Summary    map[string]int   `json:"summary"`
	Operations []operation.View `json:"operations"`
}

type observationBundle struct {
	Timestamp  string           `json:"timestamp"`
	StaleAfter string           `json:"staleAfter"`
	Summary    map[string]int   `json:"summary"`
	Servers    []health.Reading `json:"servers"`
	Nodes      []nodeReading    `json:"nodes,omitempty"`
}

type nodeReading struct {
	ID                 string     `json:"id"`
	Kind               string     `json:"kind"`
	LastHeartbeat      *time.Time `json:"lastHeartbeat,omitempty"`
	EndpointGeneration int64      `json:"endpointGeneration,omitempty"`
	Recovery           string     `json:"recovery,omitempty"`
}

// addDiagnosticEvidence attaches the journal projection and last-good
// observations. Failures are logged and skipped so a missing store does not
// void the rest of the archive.
func (s *SupportService) addDiagnosticEvidence(ctx context.Context, tarWriter *tar.Writer) {
	if s.store == nil {
		return
	}
	if err := s.addOperationsToBundle(ctx, tarWriter); err != nil {
		s.log.Error("Failed to add operations to bundle: %v", err)
		s.log.Warn("Continuing without operations.json")
	}
	if err := s.addObservationsToBundle(ctx, tarWriter); err != nil {
		s.log.Error("Failed to add observations to bundle: %v", err)
		s.log.Warn("Continuing without observations.json")
	}
}

// addOperationsToBundle records the durable operation journal in the bundle.
// An uncertain outcome is written as "unknown" rather than folded into success
// or failure, because that distinction is the point of the journal.
func (s *SupportService) addOperationsToBundle(ctx context.Context, tarWriter *tar.Writer) error {
	ops, err := s.store.ListServerOperations(ctx)
	if err != nil {
		return fmt.Errorf("list server operations: %w", err)
	}
	byID := make(map[string]*storage.Node)
	if nodes, nodeErr := s.store.ListNodes(ctx); nodeErr == nil {
		for _, node := range nodes {
			byID[node.ID] = node
		}
	} else {
		// A missing node list must not drop the journal from the bundle; it
		// only leaves every correlation unknown.
		s.log.Warn("Continuing operations.json without node correlation: %v", nodeErr)
	}
	views := operation.DescribeAllAtForNodes(ops, byID, time.Now())
	counts := operation.CountByOutcome(views)
	summary := make(map[string]int, len(counts))
	for outcome, n := range counts {
		summary[string(outcome)] = n
	}
	return writeJSONTar(tarWriter, "operations.json", operationBundle{
		Timestamp:  time.Now().Format(time.RFC3339),
		Summary:    summary,
		Operations: views,
	})
}

// addObservationsToBundle records per-server freshness: last-good join times
// and whether the stored status is still evidence. Stale is never rewritten
// as playable, stopped or failed. Player samples and hostnames are omitted.
func (s *SupportService) addObservationsToBundle(ctx context.Context, tarWriter *tar.Writer) error {
	now := time.Now().UTC()
	in := health.Input{
		CheckedAt:      now,
		StaleAfter:     health.DefaultStaleAfter,
		RunningStatus:  string(storage.StatusRunning),
		StartingStatus: string(storage.StatusCreating),
	}
	servers, err := s.store.ListServers(ctx)
	if err != nil {
		return fmt.Errorf("list servers: %w", err)
	}
	for _, server := range servers {
		obs := health.ServerObservation{
			ID:        server.ID,
			Status:    string(server.Status),
			UpdatedAt: server.UpdatedAt,
			Game:      supportJoinProbe(s.metrics, server.ID),
		}
		if server.LastStarted != nil {
			obs.StartedAt = *server.LastStarted
		}
		in.Servers = append(in.Servers, obs)
	}
	readings := health.ClassifyServers(in)
	counts := health.CountByKind(readings)
	summary := make(map[string]int, len(counts))
	for kind, n := range counts {
		summary[string(kind)] = n
	}
	payload := observationBundle{
		Timestamp:  now.Format(time.RFC3339),
		StaleAfter: health.DefaultStaleAfter.String(),
		Summary:    summary,
		Servers:    readings,
		Nodes:      s.nodeReadings(ctx, now),
	}
	return writeJSONTar(tarWriter, "observations.json", payload)
}

func (s *SupportService) nodeReadings(ctx context.Context, now time.Time) []nodeReading {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil
	}
	out := make([]nodeReading, 0, len(nodes))
	for _, node := range nodes {
		reading := nodeReading{
			ID:                 node.ID,
			Kind:               "never",
			EndpointGeneration: node.EndpointGeneration,
		}
		if node.LastHeartbeat != nil {
			hb := node.LastHeartbeat.UTC()
			reading.LastHeartbeat = &hb
			if now.Sub(hb) <= health.DefaultStaleAfter {
				reading.Kind = "fresh"
			} else {
				reading.Kind = "stale"
			}
		}
		reading.Recovery = nodeReadingRecovery(reading.Kind)
		out = append(out, reading)
	}
	return out
}

func nodeReadingRecovery(kind string) string {
	switch kind {
	case "fresh":
		return "No recovery action required; node heartbeat evidence is fresh."
	case "stale":
		return "Node heartbeat is stale; verify node connectivity and heartbeat reporting before relying on this node's evidence. Do not treat stale evidence as a current outage or as healthy."
	case "never":
		return "No heartbeat has been recorded for this node; verify the node is enrolled, enabled, and able to report heartbeats."
	default:
		return "Node evidence is incomplete; collect fresh node observations before taking destructive action."
	}
}

// supportJoinProbe copies already-collected SLP or RCON freshness. It never
// pings the game: a missing metric stays unobserved.
func supportJoinProbe(collector *metrics.Collector, serverID string) health.Probe {
	if collector == nil {
		return health.Probe{}
	}
	return joinProbeFromMetrics(collector.GetMetrics(serverID))
}

func writeJSONTar(tw *tar.Writer, name string, payload any) error {
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", name, err)
	}
	header := &tar.Header{
		Name:    name,
		Size:    int64(len(data)),
		Mode:    0644,
		ModTime: time.Now(),
	}
	if err := tw.WriteHeader(header); err != nil {
		return fmt.Errorf("write %s header: %w", name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write %s content: %w", name, err)
	}
	return nil
}

// addFileToTar adds a file to the tar archive
func addFileToTar(tw *tar.Writer, sourcePath, destPath string) error {
	file, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return err
	}

	header := &tar.Header{
		Name:    destPath,
		Size:    stat.Size(),
		Mode:    0644,
		ModTime: stat.ModTime(),
	}

	if err := tw.WriteHeader(header); err != nil {
		return err
	}

	_, err = io.Copy(tw, file)
	return err
}

// fileExists checks if a file exists
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return !os.IsNotExist(err)
}

func toInt32Slice(intSlice []int) []int32 {
	result := make([]int32, len(intSlice))
	for i, v := range intSlice {
		result[i] = int32(v)
	}
	return result
}

// getVersionInfo gets version information for the application
func getVersionInfo() string {
	// Check env var first
	if appV := os.Getenv("APP_VERSION"); appV != "" {
		return appV
	}

	// Check version file stored in home
	if home, err := os.UserHomeDir(); err == nil {
		versionFile := filepath.Join(home, ".CARBONPANEL")
		if data, err := os.ReadFile(versionFile); err == nil {
			if v := strings.TrimSpace(string(data)); v != "" {
				return v
			}
		}
	}

	info, err := buildinfo.ReadFile(os.Args[0])
	if err != nil {
		return "unknown"
	}

	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}

	return "unknown"
}

// GetApplicationLogs returns the application log file content
func (s *SupportService) GetApplicationLogs(ctx context.Context, req *connect.Request[v1.GetApplicationLogsRequest]) (*connect.Response[v1.GetApplicationLogsResponse], error) {
	logFilePath := s.log.GetLogFilePath()
	if logFilePath == "" {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("logging to file is not enabled"))
	}

	if !fileExists(logFilePath) {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("log file not found"))
	}

	// Get file info for size
	fileInfo, err := os.Stat(logFilePath)
	if err != nil {
		s.log.Error("Failed to stat log file: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to get log file info"))
	}

	// Read log file content
	content, err := os.ReadFile(logFilePath)
	if err != nil {
		s.log.Error("Failed to read log file: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to read log file"))
	}

	// If tail is specified, only return the last N lines
	tail := int(req.Msg.Tail)
	if tail > 0 {
		lines := strings.Split(string(content), "\n")
		if len(lines) > tail {
			lines = lines[len(lines)-tail:]
		}
		content = []byte(strings.Join(lines, "\n"))
	}

	return connect.NewResponse(&v1.GetApplicationLogsResponse{
		Content:  string(content),
		Filename: filepath.Base(logFilePath),
		Size:     fileInfo.Size(),
	}), nil
}
