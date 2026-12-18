// Copyright 2026 Chaos Mesh Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// See the License for the specific language governing permissions and
// limitations under the License.

package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/server/utils"
)

func TestHTTPAttackRoute(t *testing.T) {
	router, store := newAttackRouter(t)
	uid := uuid.NewString()
	var requests int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"malformed", "{", http.StatusBadRequest},
		{"invalid", `{"action":"delay","target":"Request","proxy_ports":[80],"delay":"invalid"}`, http.StatusBadRequest},
		{"missing count", `{"action":"request","url":"http://localhost"}`, http.StatusBadRequest},
		{"zero count", `{"action":"request","url":"http://localhost","count":0}`, http.StatusBadRequest},
		{"negative count", `{"action":"request","url":"http://localhost","count":-1}`, http.StatusBadRequest},
		{"zero scheduled duration", fmt.Sprintf(`{"action":"request","url":%q,"count":1,"schedule":"@every 1h","duration":"0s"}`, target.URL), http.StatusBadRequest},
		{"request", fmt.Sprintf(`{"action":"request","url":%q,"count":1,"uid":%q}`, target.URL, uid), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/attack/http", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if tc.status == http.StatusOK {
				var body utils.Response
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body.UID != uid {
					t.Fatalf("UID = %q", body.UID)
				}
			}
		})
	}
	if atomic.LoadInt32(&requests) != 1 {
		t.Errorf("target received %d requests, want 1", requests)
	}
	exps, err := store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(exps) != 1 {
		t.Fatalf("persisted %d experiments, want 1", len(exps))
	}
	if exps[0].Kind != core.HTTPAttack || exps[0].Status != core.Success || exps[0].LaunchMode != core.ServerMode {
		t.Fatalf("unexpected persisted experiment: %+v", exps[0])
	}
}

func TestScheduledHTTPRequest(t *testing.T) {
	for _, tc := range []struct{ name, durationField, status string }{
		{"scheduled-count", "", core.RunSuccess},
		{"scheduled-timed", `,"duration":"1ms"`, core.RunRecovered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := uuid.NewString()
			router, server := newAttackTestServer(t)
			var gets atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					gets.Add(1)
				}
			}))
			defer target.Close()
			body := fmt.Sprintf(`{"uid":%q,"action":"request","url":%q,"count":2,"schedule":"@every 1h"%s}`, uid, target.URL, tc.durationField)
			requestAttack(t, router, http.MethodPost, "/api/attack/http", body, http.StatusOK)
			require.Zero(t, gets.Load())
			entries := server.chaos.Cron.Entries()
			require.Len(t, entries, 1)
			entries[0].Job.Run()
			require.Equal(t, int32(2), gets.Load())
			history, err := server.chaos.ExpRun.ListByExperimentUID(t.Context(), uid)
			require.NoError(t, err)
			require.Len(t, history, 1)
			require.Equal(t, tc.status, history[0].Status, history[0].Message)
		})
	}
}
