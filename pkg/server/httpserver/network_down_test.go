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
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/server/utils"
)

func TestHTTPNetworkNICDownAsyncAndRecover(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Symlink("/bin/bash", filepath.Join(dir, "bash")))
	for name, script := range map[string]string{
		"ifconfig": `case "$#:$1" in
1:missing0) echo "missing0: Device not found" >&2; exit 1;;
1:*) printf '%s: flags=4163<UP,RUNNING>  mtu 1500\n        inet 192.0.2.1  netmask 255.255.255.0\n' "$1"; exit 0;;
esac
echo "$*" >> "$CHAOSD_TEST_NIC_DIR/calls"`,
		"sleep": `echo "sleep $*" >> "$CHAOSD_TEST_NIC_DIR/calls"
while [ -d "$CHAOSD_TEST_NIC_DIR" ] && [ ! -f "$CHAOSD_TEST_NIC_DIR/resume" ]; do /bin/sleep 0.02; done`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700))
	}
	t.Setenv("PATH", dir)
	t.Setenv("CHAOSD_TEST_NIC_DIR", dir)
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "resume"), nil, 0600) })

	router, server := newAttackTestServer(t)

	// Invalid device name fails validation synchronously with 400.
	requestAttack(t, router, http.MethodPost, "/api/attack/network",
		`{"action":"down","device":"-a","duration":"30s"}`, http.StatusBadRequest)

	// Non-existent interface fails pre-check synchronously with 500 before any down.
	requestAttack(t, router, http.MethodPost, "/api/attack/network",
		`{"action":"down","device":"missing0","duration":"30s"}`, http.StatusInternalServerError)

	// Timed down returns 200 immediately without waiting for the 30s sleep,
	// and before ifconfig down executes on the interface.
	uid := uuid.NewString()
	start := time.Now()
	resp := requestAttack(t, router, http.MethodPost, "/api/attack/network",
		fmt.Sprintf(`{"uid":%q,"action":"down","device":"mock0","duration":"30s"}`, uid), http.StatusOK)
	require.Less(t, time.Since(start), 2*time.Second)

	var body utils.Response
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Equal(t, uid, body.UID)

	// Because ReleaseNICDown waits for settle after flushing the response,
	// ifconfig down has not run at the moment the handler returns.
	callsPath := filepath.Join(dir, "calls")
	initial, _ := os.ReadFile(callsPath)
	require.Empty(t, string(initial))

	// After the settle delay, the helper brings the interface down and sleeps.
	require.Eventually(t, func() bool {
		data, _ := os.ReadFile(callsPath)
		return string(data) == "mock0 down\nsleep 30\n"
	}, 5*time.Second, 10*time.Millisecond)

	// Early DELETE stops the helper and brings the interface up.
	requestAttack(t, router, http.MethodDelete, "/api/attack/"+uid, "", http.StatusOK)
	data, err := os.ReadFile(callsPath)
	require.NoError(t, err)
	require.Equal(t, "mock0 down\nsleep 30\nmock0 192.0.2.1 up\n", string(data))

	// Experiment is marked Destroyed and a repeat DELETE is idempotent.
	exp, err := server.exp.FindByUid(t.Context(), uid)
	require.NoError(t, err)
	require.Equal(t, core.Destroyed, exp.Status)
	requestAttack(t, router, http.MethodDelete, "/api/attack/"+uid, "", http.StatusOK)
}
