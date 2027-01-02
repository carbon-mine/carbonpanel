// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package connecttransport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"connectrpc.com/connect"
)

func TestPanelOptionsLogBeforeAuthentication(t *testing.T) {
	var events []string
	logging := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			events = append(events, "log")
			return next(ctx, req)
		}
	})
	auth := connect.UnaryInterceptorFunc(func(connect.UnaryFunc) connect.UnaryFunc {
		return func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
			events = append(events, "deny")
			return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("denied"))
		}
	})
	const path = "/carbonpanel.v1.AuthService/GetAuthStatus"
	handler := connect.NewUnaryHandler(path, func(context.Context, *connect.Request[v1.GetAuthStatusRequest]) (*connect.Response[v1.GetAuthStatusResponse], error) {
		t.Fatal("denied request reached service")
		return nil, nil
	}, PanelOptions(logging, auth)...)
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || !slices.Equal(events, []string{"log", "deny"}) {
		t.Fatalf("status %d, events %v", w.Code, events)
	}
}
