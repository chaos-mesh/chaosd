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
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"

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

func TestHTTPProxyHelper(t *testing.T) {
	mode := os.Getenv("CHAOSD_TPROXY_MODE")
	if mode == "" {
		return
	}
	time.AfterFunc(10*time.Second, func() { os.Exit(3) })
	require.NoError(t, os.WriteFile(os.Getenv("CHAOSD_TPROXY_PID"), []byte(strconv.Itoa(os.Getpid())), 0600))
	stdin := bufio.NewReader(os.Stdin)
	req, err := http.ReadRequest(stdin)
	require.NoError(t, err)
	require.Equal(t, http.MethodPut, req.Method)
	require.Equal(t, "/", req.RequestURI)
	_, err = io.Copy(io.Discard, req.Body)
	require.NoError(t, err)
	if mode == "crash" {
		os.Exit(1)
	}

	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		os.Exit(0)
	}()
	switch mode {
	case "ok":
		fmt.Fprint(os.Stdout, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	case "error":
		fmt.Fprint(os.Stdout, "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 6\r\n\r\nfailed")
	case "truncated":
		fmt.Fprint(os.Stdout, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\n")
		os.Stdout.Close()
	}
	// Interactive tproxy exits on EOF. Only SIGTERM should end this test cleanly.
	_, _ = io.Copy(io.Discard, stdin)
	os.Exit(2)
}

func setupHTTPProxy(t *testing.T, mode string) string {
	t.Helper()
	dir := t.TempDir()
	binary, err := os.Executable()
	require.NoError(t, err)
	// Recover checks the process name before sending SIGTERM.
	helper := filepath.Join(dir, "tproxy-test")
	require.NoError(t, os.Link(binary, helper))
	t.Setenv("CHAOSD_TPROXY_HELPER", helper)
	t.Setenv("CHAOSD_TPROXY_MODE", mode)
	pidFile := filepath.Join(dir, "pid")
	t.Setenv("CHAOSD_TPROXY_PID", pidFile)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	const wrapper = "#!/bin/sh\nexec \"$CHAOSD_TPROXY_HELPER\" -test.run=^TestHTTPProxyHelper$\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tproxy"), []byte(wrapper), 0700))
	return pidFile
}

func TestHTTPProxyRecover(t *testing.T) {
	setupHTTPProxy(t, "ok")
	config := &core.HTTPAttackConfig{Logger: logr.Discard()}
	require.NoError(t, HTTPAttack.Attack(config, Environment{}))
	require.Positive(t, config.ProxyPID)

	// Allow the helper to observe EOF before checking for an early exit.
	time.Sleep(150 * time.Millisecond)
	require.NoError(t, syscall.Kill(config.ProxyPID, 0), "proxy exited before recovery")
	_, err := os.Stat(fmt.Sprintf("/proc/%d", config.ProxyPID))
	require.NoError(t, err, "proxy exited before recovery")

	exp := core.Experiment{Kind: core.HTTPAttack, RecoverCommand: config.RecoverData()}
	require.NoError(t, HTTPAttack.Recover(exp, Environment{}))
	requireProcessGone(t, int32(config.ProxyPID))
}

func TestHTTPProxyRecoverAlreadyExited(t *testing.T) {
	setupHTTPProxy(t, "ok")
	config := &core.HTTPAttackConfig{Logger: logr.Discard()}
	require.NoError(t, HTTPAttack.Attack(config, Environment{}))
	require.Positive(t, config.ProxyPID)

	require.NoError(t, syscall.Kill(config.ProxyPID, syscall.SIGTERM))
	requireProcessGone(t, int32(config.ProxyPID))

	exp := core.Experiment{Kind: core.HTTPAttack, RecoverCommand: config.RecoverData()}
	require.NoError(t, HTTPAttack.Recover(exp, Environment{}))
}

func TestHTTPProxyStartupFailure(t *testing.T) {
	for _, tc := range []struct{ mode, message string }{
		{"error", "500 Internal Server Error: failed"},
		{"truncated", "cannot read response body"},
		{"crash", "cannot read response"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			pidFile := setupHTTPProxy(t, tc.mode)
			config := &core.HTTPAttackConfig{Logger: logr.Discard()}
			err := HTTPAttack.Attack(config, Environment{})
			require.ErrorContains(t, err, tc.message)
			require.Zero(t, config.ProxyPID)

			data, err := os.ReadFile(pidFile)
			require.NoError(t, err)
			pid, err := strconv.Atoi(string(data))
			require.NoError(t, err)
			_, err = syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
			require.ErrorIs(t, err, syscall.ECHILD, "proxy was not reaped")
		})
	}
}
