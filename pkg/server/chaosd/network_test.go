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

package chaosd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestTimedNICDownSurvivesParentExit(t *testing.T) {
	if dir := os.Getenv("CHAOSD_TEST_NIC_DIR"); dir != "" {
		// Only the mock tools below are available to the attack.
		t.Setenv("PATH", dir)
		options := &core.NetworkCommand{Device: "mock0"}
		options.Action = core.NetworkNICDownAction
		options.Duration = "500ms"
		require.NoError(t, NetworkAttack.Attack(options, Environment{Chaos: &Server{}}))
		return
	}

	t.Run("parent killed", func(t *testing.T) {
		testTimedNICDown(t, syscall.SIGKILL)
	})
	t.Run("terminal interrupt", func(t *testing.T) {
		testTimedNICDown(t, syscall.SIGINT)
	})
}

func testTimedNICDown(t *testing.T, sig syscall.Signal) {
	dir := t.TempDir()
	require.NoError(t, os.Symlink("/bin/bash", filepath.Join(dir, "bash")))
	for name, script := range map[string]string{
		"awk":      `echo 192.0.2.1`,
		"ifconfig": `if [ "$#" -gt 1 ]; then echo "$*" >> calls; fi`,
		"sleep": `trap 'exit 130' INT
echo "sleep $*" >> calls
while [ -d "$CHAOSD_TEST_NIC_DIR" ] && [ ! -f resume ]; do /bin/sleep 0.02; done`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700))
	}

	binary, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	parent := exec.CommandContext(ctx, binary, "-test.run=^TestTimedNICDownSurvivesParentExit$")
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	parent.Dir = dir
	parent.Env = append(os.Environ(), "CHAOSD_TEST_NIC_DIR="+dir)
	require.NoError(t, parent.Start())
	defer func() {
		if parent.ProcessState == nil {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	}()

	waitForCalls := func(want string) {
		t.Helper()
		require.Eventually(t, func() bool {
			got, _ := os.ReadFile(filepath.Join(dir, "calls"))
			return string(got) == want
		}, 5*time.Second, 10*time.Millisecond, "expected mock commands %q", want)
	}
	const waiting = "mock0 down\nsleep 0.5\n"
	waitForCalls(waiting)
	if sig == syscall.SIGINT {
		// Ctrl+C targets the whole foreground group. Only signal our isolated helper group.
		pgid, err := syscall.Getpgid(parent.Process.Pid)
		require.NoError(t, err)
		require.Greater(t, pgid, 1)
		require.Equal(t, parent.Process.Pid, pgid)
		require.NotEqual(t, syscall.Getpgrp(), pgid)
		require.NoError(t, syscall.Kill(-pgid, sig))
	} else {
		require.NoError(t, parent.Process.Signal(sig))
	}
	require.Error(t, parent.Wait())
	require.NoError(t, ctx.Err())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "resume"), nil, 0600))
	waitForCalls(waiting + "mock0 192.0.2.1 up\n")
}

type failingTCQueryStore struct {
	core.TCRuleStore
	err error
}

func (*failingTCQueryStore) DeleteByExperiment(context.Context, string) error {
	return nil
}

func (s *failingTCQueryStore) FindByDevice(context.Context, string) ([]*core.TCRule, error) {
	return nil, s.err
}

func TestRecoverTCQueryFailure(t *testing.T) {
	queryErr := errors.New("TC rule query failed")
	// A nil daemon makes any SetTcs call fail before it can change host rules.
	server := &Server{tcRule: &failingTCQueryStore{err: queryErr}}
	if err := server.recoverTC(uuid.NewString(), "eth0"); !errors.Is(err, queryErr) {
		t.Fatalf("recoverTC error = %v, want query error", err)
	}
}
