// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"connectrpc.com/connect"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/activity"
	"carbonmine.dev/panel/internal/auth"
	"carbonmine.dev/panel/internal/command"
	"carbonmine.dev/panel/internal/config"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
)

type commandAuditExecutor struct {
	output string
	err    error
}

func (e commandAuditExecutor) ExecCommand(context.Context, string, string) (string, error) {
	return e.output, e.err
}

// newCommandAuditTestService runs SendCommand against a loopback Docker API
// that reports its container as running, while the command sender uses the
// supplied in-process executor.
func newCommandAuditTestService(t *testing.T, executor command.DockerExecutor) (*ServerService, *storage.Store) {
	t.Helper()

	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })

	dockerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/cont-audit/json") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":    "cont-audit",
				"State": map[string]any{"Status": "running", "Running": true},
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(dockerAPI.Close)

	dockerCli, err := docker.NewClient("tcp://"+strings.TrimPrefix(dockerAPI.URL, "http://"), logger.New())
	if err != nil {
		t.Fatalf("create docker test client: %v", err)
	}
	t.Cleanup(func() { _ = dockerCli.Close() })

	if err := store.CreateServer(context.Background(), &storage.Server{
		ID:          "srv-command",
		Name:        "Command audit",
		NodeID:      "local",
		ContainerID: "cont-audit",
		Status:      storage.StatusRunning,
	}); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	cfg := &config.Config{}
	return &ServerService{
		store:  store,
		docker: dockerCli,
		sender: command.NewSender(store, cfg, executor, nil),
		config: cfg,
		log:    logger.New(),
	}, store
}

func commandAuditRows(t *testing.T, store *storage.Store) []storage.ActivityLog {
	t.Helper()
	var rows []storage.ActivityLog
	if err := store.DB().Where("event = ?", activity.EventServerCommand).Find(&rows).Error; err != nil {
		t.Fatalf("query command audit rows: %v", err)
	}
	return rows
}

func TestSendCommandWritesOneBoundedAuditRow(t *testing.T) {
	svc, store := newCommandAuditTestService(t, commandAuditExecutor{output: "ok"})
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "actor-1", Username: "alice"})
	commandText := "say " + strings.Repeat("x", 600)

	res, err := svc.SendCommand(ctx, connect.NewRequest(&v1.SendCommandRequest{
		Id:      "srv-command",
		Command: commandText,
		Silent:  boolPtr(true),
	}))
	if err != nil {
		t.Fatalf("SendCommand: %v", err)
	}
	if !res.Msg.Success {
		t.Fatalf("SendCommand success = false, error = %q", res.Msg.Error)
	}

	rows := commandAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("command audit rows = %d, want exactly one", len(rows))
	}
	row := rows[0]
	if row.ActorID != "actor-1" || row.ActorName != "alice" {
		t.Fatalf("audit actor = (%q, %q), want actor-1/alice", row.ActorID, row.ActorName)
	}
	if row.Event != activity.EventServerCommand {
		t.Fatalf("audit event = %q, want %q", row.Event, activity.EventServerCommand)
	}
	if row.SubjectTyp != "server" || row.SubjectID != "srv-command" || row.ServerID != "srv-command" {
		t.Fatalf("audit subject = (%q, %q, %q), want server/srv-command/srv-command",
			row.SubjectTyp, row.SubjectID, row.ServerID)
	}
	if row.RequestID != "" {
		t.Fatalf("audit request id = %q, want empty because SendCommand has no request id", row.RequestID)
	}

	var props map[string]any
	if err := json.Unmarshal([]byte(row.Properties), &props); err != nil {
		t.Fatalf("decode audit properties %q: %v", row.Properties, err)
	}
	if got := props["command"]; got != "say" {
		t.Fatalf("audit command = %v, want only the verb say", got)
	}
	if got := props["command_length"]; got != float64(len(commandText)) {
		t.Fatalf("audit command_length = %v, want %d", got, len(commandText))
	}
	if props["silent"] != true {
		t.Fatalf("audit silent = %v, want true", props["silent"])
	}
	if props["success"] != true {
		t.Fatalf("audit success = %v, want true", props["success"])
	}
	if _, ok := props["error"]; ok {
		t.Fatalf("successful command audit carried an error: %v", props["error"])
	}
	if strings.Contains(row.Properties, strings.Repeat("x", 20)) {
		t.Fatal("audit properties carry console command arguments")
	}
}

func TestSendCommandAuditStoresVerbButNotArguments(t *testing.T) {
	svc, store := newCommandAuditTestService(t, commandAuditExecutor{output: "ok"})
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "actor-login", Username: "dana"})
	commandText := "/login s3cret hunter2"

	res, err := svc.SendCommand(ctx, connect.NewRequest(&v1.SendCommandRequest{
		Id:      "srv-command",
		Command: commandText,
	}))
	if err != nil {
		t.Fatalf("SendCommand: %v", err)
	}
	if !res.Msg.Success {
		t.Fatalf("SendCommand success = false, error = %q", res.Msg.Error)
	}

	rows := commandAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("command audit rows = %d, want exactly one", len(rows))
	}
	row := rows[0]
	for _, secret := range []string{"s3cret", "hunter2"} {
		if strings.Contains(row.Properties, secret) {
			t.Fatalf("audit properties leak command argument %q: %s", secret, row.Properties)
		}
	}

	var props map[string]any
	if err := json.Unmarshal([]byte(row.Properties), &props); err != nil {
		t.Fatalf("decode audit properties %q: %v", row.Properties, err)
	}
	if got := props["command"]; got != "/login" {
		t.Fatalf("audit command = %v, want the verb /login", got)
	}
	if got := props["command_length"]; got != float64(len(commandText)) {
		t.Fatalf("audit command_length = %v, want %d bytes", got, len(commandText))
	}
	if props["success"] != true {
		t.Fatalf("audit success = %v, want true", props["success"])
	}
}

func TestSendCommandAuditBoundsMultibyteVerb(t *testing.T) {
	svc, store := newCommandAuditTestService(t, commandAuditExecutor{output: "ok"})
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "actor-verb", Username: "erin"})
	verb := strings.Repeat("é", 40) // 80 bytes, over the 64-byte verb bound
	commandText := verb + " argument"

	if _, err := svc.SendCommand(ctx, connect.NewRequest(&v1.SendCommandRequest{
		Id:      "srv-command",
		Command: commandText,
	})); err != nil {
		t.Fatalf("SendCommand: %v", err)
	}

	rows := commandAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("command audit rows = %d, want exactly one", len(rows))
	}
	var props map[string]any
	if err := json.Unmarshal([]byte(rows[0].Properties), &props); err != nil {
		t.Fatalf("decode audit properties %q: %v", rows[0].Properties, err)
	}
	gotVerb, _ := props["command"].(string)
	if len(gotVerb) > 64 {
		t.Fatalf("audit command is %d bytes, want at most 64", len(gotVerb))
	}
	if !utf8.ValidString(gotVerb) {
		t.Fatalf("audit command split a UTF-8 rune: %q", gotVerb)
	}
	if gotVerb != strings.Repeat("é", 32) {
		t.Fatalf("audit command = %q, want 32 runes (64 bytes) of the verb", gotVerb)
	}
	if strings.Contains(rows[0].Properties, "argument") {
		t.Fatalf("audit properties carry command arguments: %s", rows[0].Properties)
	}
	if got := props["command_length"]; got != float64(len(commandText)) {
		t.Fatalf("audit command_length = %v, want %d bytes", got, len(commandText))
	}
}

func TestSendCommandFailureStillWritesOneAuditRow(t *testing.T) {
	svc, store := newCommandAuditTestService(t, commandAuditExecutor{err: errors.New("sender unavailable")})
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "actor-2", Username: "bob"})

	res, err := svc.SendCommand(ctx, connect.NewRequest(&v1.SendCommandRequest{
		Id:      "srv-command",
		Command: "list",
	}))
	if err != nil {
		t.Fatalf("SendCommand returned transport error %v, want a soft failure response", err)
	}
	if res.Msg.Success {
		t.Fatal("SendCommand success = true, want false")
	}
	if !strings.Contains(res.Msg.Error, "sender unavailable") {
		t.Fatalf("SendCommand error = %q, want the sender failure", res.Msg.Error)
	}

	rows := commandAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("command audit rows = %d, want exactly one after a failed send", len(rows))
	}
	row := rows[0]
	if row.ActorID != "actor-2" || row.SubjectID != "srv-command" {
		t.Fatalf("failed-send audit lacks actor/server: %+v", row)
	}
	var props map[string]any
	if err := json.Unmarshal([]byte(row.Properties), &props); err != nil {
		t.Fatalf("decode audit properties %q: %v", row.Properties, err)
	}
	if got := props["command"]; got != "list" {
		t.Fatalf("audit command = %v, want the verb list", got)
	}
	if got := props["command_length"]; got != float64(len("list")) {
		t.Fatalf("audit command_length = %v, want %d", got, len("list"))
	}
	if props["success"] != false {
		t.Fatalf("audit success = %v, want false", props["success"])
	}
	errText, _ := props["error"].(string)
	if !strings.Contains(errText, "sender unavailable") {
		t.Fatalf("audit error = %q, want the sender failure", errText)
	}
}

func TestSendCommandFailureBoundsErrorPropertyOnRuneBoundary(t *testing.T) {
	longError := strings.Repeat("é", 400) // 800 bytes, over the 512-byte property bound
	svc, store := newCommandAuditTestService(t, commandAuditExecutor{err: errors.New(longError)})
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "actor-4", Username: "frank"})

	if _, err := svc.SendCommand(ctx, connect.NewRequest(&v1.SendCommandRequest{
		Id:      "srv-command",
		Command: "list",
	})); err != nil {
		t.Fatalf("SendCommand: %v", err)
	}

	rows := commandAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("command audit rows = %d, want exactly one", len(rows))
	}
	var props map[string]any
	if err := json.Unmarshal([]byte(rows[0].Properties), &props); err != nil {
		t.Fatalf("decode audit properties %q: %v", rows[0].Properties, err)
	}
	errText, _ := props["error"].(string)
	if len(errText) > 512 {
		t.Fatalf("audit error is %d bytes, want at most 512", len(errText))
	}
	if !utf8.ValidString(errText) {
		t.Fatalf("audit error split a UTF-8 rune: %q", errText)
	}
	if !strings.HasSuffix(errText, "...") {
		t.Fatalf("audit error = %q, want a truncation marker", errText)
	}
	if !utf8.ValidString(strings.TrimSuffix(errText, "...")) {
		t.Fatalf("audit error did not cut on a rune boundary: %q", errText)
	}
	if !strings.Contains(errText, "é") {
		t.Fatalf("audit error = %q, want the multibyte error content", errText)
	}
}

func TestSendCommandRejectedRequestsWriteNoAuditRow(t *testing.T) {
	svc, store := newCommandAuditTestService(t, commandAuditExecutor{output: "ok"})
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "actor-5", Username: "grace"})

	if _, err := svc.SendCommand(ctx, connect.NewRequest(&v1.SendCommandRequest{
		Id:      "srv-missing",
		Command: "list",
	})); err == nil {
		t.Fatal("SendCommand with an unknown server returned nil error")
	}

	if _, err := svc.SendCommand(ctx, connect.NewRequest(&v1.SendCommandRequest{
		Id:      "srv-command",
		Command: "",
	})); err == nil {
		t.Fatal("SendCommand with an empty command returned nil error")
	}

	if rows := commandAuditRows(t, store); len(rows) != 0 {
		t.Fatalf("rejected commands wrote %d audit rows, want zero: %+v", len(rows), rows)
	}
}

func TestAuditServerLifecycleRowShapeUnchanged(t *testing.T) {
	store := setupTestStore(t)
	defer func() { _ = store.Close() }()
	svc := &ServerService{store: store, log: logger.New()}
	ctx := auth.WithUser(context.Background(), &auth.AuthenticatedUser{ID: "actor-3", Username: "carol"})

	svc.auditServerLifecycle(ctx, "203.0.113.7", activity.EventServerStart, "srv-life", " req-life ")

	var rows []storage.ActivityLog
	if err := store.DB().Where("event = ?", activity.EventServerStart).Find(&rows).Error; err != nil {
		t.Fatalf("query lifecycle audit rows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("lifecycle audit rows = %d, want exactly one", len(rows))
	}
	row := rows[0]
	if row.ActorID != "actor-3" || row.ActorName != "carol" {
		t.Fatalf("lifecycle actor = (%q, %q), want actor-3/carol", row.ActorID, row.ActorName)
	}
	if row.IP != "203.0.113.7" || row.Event != activity.EventServerStart {
		t.Fatalf("lifecycle row = ip %q event %q", row.IP, row.Event)
	}
	if row.SubjectTyp != "server" || row.SubjectID != "srv-life" {
		t.Fatalf("lifecycle subject = (%q, %q), want server/srv-life", row.SubjectTyp, row.SubjectID)
	}
	if row.ServerID != "" {
		t.Fatalf("lifecycle server id = %q, want empty as before", row.ServerID)
	}
	if row.Properties != "" {
		t.Fatalf("lifecycle properties = %q, want empty as before", row.Properties)
	}
	if row.RequestID != "req-life" {
		t.Fatalf("lifecycle request id = %q, want trimmed req-life", row.RequestID)
	}
}
