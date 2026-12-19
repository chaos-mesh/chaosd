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
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package chaosd

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-logr/logr"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestAttackHTTPRequestConnPool(t *testing.T) {
	for _, tc := range []struct {
		name           string
		enableConnPool bool
		wantConns      int
	}{
		{"disabled", false, 3},
		{"enabled", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := newHTTPAttackTransport(tc.enableConnPool).DisableKeepAlives; got == tc.enableConnPool {
				t.Fatalf("DisableKeepAlives = %v, want %v", got, !tc.enableConnPool)
			}
			var (
				mu    sync.Mutex
				addrs = make(map[string]struct{})
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				addrs[r.RemoteAddr] = struct{}{}
				mu.Unlock()
				_, _ = w.Write([]byte("ok"))
			}))
			defer srv.Close()

			err := attackHTTPRequest(&core.HTTPAttackConfig{
				Logger: logr.Discard(),
				HTTPRequestConfig: core.HTTPRequestConfig{
					URL:            srv.URL,
					EnableConnPool: tc.enableConnPool,
					Count:          3,
				},
			})
			if err != nil {
				t.Fatalf("attackHTTPRequest failed: %v", err)
			}
			if len(addrs) != tc.wantConns {
				t.Fatalf("distinct connections = %d, want %d", len(addrs), tc.wantConns)
			}
		})
	}
}
