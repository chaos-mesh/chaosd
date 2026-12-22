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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

const (
	nicDown    = "mock0 down\n"
	nicUp      = "mock0 192.0.2.1 up\n"
	testNICUID = "6f1c1d4e-3c55-4c55-9d43-6b8b6a1d1f00"
)

// writeNICDownTools installs mock ifconfig and sleep commands in dir.
// ifconfig records state changes, and sleep blocks until the resume file
// exists, so tests control when a helper would restore the interface.
func writeNICDownTools(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, os.Symlink("/bin/bash", filepath.Join(dir, "bash")))
	for name, script := range map[string]string{
		"ifconfig": `case "$#:$1" in
1:missing0) echo "missing0: error fetching interface information: Device not found" >&2; exit 1;;
1:noip0) echo "noip0: flags=4098<BROADCAST,MULTICAST>  mtu 1500"; exit 0;;
1:*) printf '%s: flags=4163<UP,RUNNING>  mtu 1500\n        inet 192.0.2.1  netmask 255.255.255.0\n' "$1"; exit 0;;
esac
echo "$*" >> "$CHAOSD_TEST_NIC_DIR/calls"`,
		"sleep": `echo "sleep $*" >> "$CHAOSD_TEST_NIC_DIR/calls"
while [ -d "$CHAOSD_TEST_NIC_DIR" ] && [ ! -f "$CHAOSD_TEST_NIC_DIR/resume" ]; do /bin/sleep 0.02; done`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700))
	}
}

type nicDownFixture struct{ dir string }

func newNICDownFixture(t *testing.T) nicDownFixture {
	t.Helper()
	f := nicDownFixture{dir: t.TempDir()}
	writeNICDownTools(t, f.dir)
	t.Setenv("PATH", f.dir)
	t.Setenv("CHAOSD_TEST_NIC_DIR", f.dir)
	// Let any helper still sleeping finish before the directory is removed.
	t.Cleanup(f.resume)
	return f
}

func (f nicDownFixture) calls() string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "calls"))
	return string(data)
}

func (f nicDownFixture) resume() {
	_ = os.WriteFile(filepath.Join(f.dir, "resume"), nil, 0600)
}

func (f nicDownFixture) waitCalls(t *testing.T, want string) {
	t.Helper()
	require.Eventually(t, func() bool { return f.calls() == want }, 5*time.Second, 10*time.Millisecond,
		"expected mock commands %q, got %q", want, f.calls())
}

// requireStableCalls checks that no stale helper changes the interface later.
func (f nicDownFixture) requireStableCalls(t *testing.T, want string) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, want, f.calls())
}

func nicDownCommand(device, duration string) *core.NetworkCommand {
	attack := core.NewNetworkCommand()
	attack.Action = core.NetworkNICDownAction
	attack.Device = device
	attack.Duration = duration
	return attack
}

func requireProcessGone(t *testing.T, pid int32) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
		return os.IsNotExist(err)
	}, 5*time.Second, 10*time.Millisecond, "helper %d was not reaped", pid)
}

func setNICDownTimings(t *testing.T, gate, settle time.Duration) {
	t.Helper()
	oldGate, oldSettle := nicDownGateTimeout, nicDownSettle
	nicDownGateTimeout, nicDownSettle = gate, settle
	t.Cleanup(func() { nicDownGateTimeout, nicDownSettle = oldGate, oldSettle })
}

func recoverNICDownExperiment(s *Server, attack *core.NetworkCommand, uid string) error {
	exp := core.Experiment{Uid: uid, Kind: core.NetworkAttack, RecoverCommand: attack.RecoverData()}
	return NetworkAttack.Recover(exp, Environment{AttackUid: uid, Chaos: s})
}

func TestNICDownReturnsBeforeRestore(t *testing.T) {
	f := newNICDownFixture(t)
	s := &Server{}
	attack := nicDownCommand("mock0", "30s")

	require.NoError(t, NetworkAttack.Attack(attack, Environment{AttackUid: testNICUID, Chaos: s}))
	require.Equal(t, "192.0.2.1", attack.IPAddress)
	require.Positive(t, attack.NICDownPid)
	require.Contains(t, attack.RecoverData(), fmt.Sprintf(`"nic-down-pid":%d`, attack.NICDownPid))
	f.waitCalls(t, nicDown+"sleep 30\n")

	f.resume()
	f.waitCalls(t, nicDown+"sleep 30\n"+nicUp)
	requireProcessGone(t, attack.NICDownPid)
	require.Nil(t, s.nicDown.get(testNICUID))
}

func TestNICDownPrecheckFailures(t *testing.T) {
	for _, tc := range []struct{ name, device, duration string }{
		{"missing device", "missing0", "30s"},
		{"no IPv4 address", "noip0", "30s"},
		{"invalid duration", "mock0", "abc"},
		{"indefinite duration", "mock0", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNICDownFixture(t)
			s := &Server{}
			attack := nicDownCommand(tc.device, tc.duration)
			attack.NICDownPid = 42 // a caller-supplied value must not survive a failed attack

			require.Error(t, NetworkAttack.Attack(attack, Environment{AttackUid: testNICUID, Chaos: s, holdNICDown: true}))
			require.Zero(t, attack.NICDownPid)
			require.Nil(t, s.nicDown.get(testNICUID))
			f.requireStableCalls(t, "")
		})
	}
}

func TestNICDownHeldUntilReleased(t *testing.T) {
	t.Run("released after response", func(t *testing.T) {
		setNICDownTimings(t, 5*time.Second, 10*time.Millisecond)
		f := newNICDownFixture(t)
		s := &Server{}
		attack := nicDownCommand("mock0", "30s")

		require.NoError(t, s.applyNICDown(attack, Environment{AttackUid: testNICUID, Chaos: s, holdNICDown: true}))
		f.requireStableCalls(t, "")
		s.ReleaseNICDown(testNICUID)
		f.waitCalls(t, nicDown+"sleep 30\n")
		require.NoError(t, recoverNICDownExperiment(s, attack, testNICUID))
	})
	t.Run("gate timeout", func(t *testing.T) {
		setNICDownTimings(t, 100*time.Millisecond, 10*time.Millisecond)
		f := newNICDownFixture(t)
		s := &Server{}
		attack := nicDownCommand("mock0", "30s")

		require.NoError(t, s.applyNICDown(attack, Environment{AttackUid: testNICUID, Chaos: s, holdNICDown: true}))
		f.waitCalls(t, nicDown+"sleep 30\n")
		require.NoError(t, recoverNICDownExperiment(s, attack, testNICUID))
	})
}

func TestNICDownEarlyRecover(t *testing.T) {
	t.Run("while sleeping", func(t *testing.T) {
		f := newNICDownFixture(t)
		attack := nicDownCommand("mock0", "30s")
		require.NoError(t, NetworkAttack.Attack(attack, Environment{AttackUid: testNICUID, Chaos: &Server{}}))
		f.waitCalls(t, nicDown+"sleep 30\n")

		// A fresh server has only the persisted PID, like CLI recovery or a restarted service.
		require.NoError(t, recoverNICDownExperiment(&Server{}, attack, testNICUID))
		require.Equal(t, nicDown+"sleep 30\n"+nicUp, f.calls())
		requireProcessGone(t, attack.NICDownPid)
		f.resume()
		f.requireStableCalls(t, nicDown+"sleep 30\n"+nicUp)

		// Repeating recovery only brings the interface up again.
		require.NoError(t, recoverNICDownExperiment(&Server{}, attack, testNICUID))
		require.Equal(t, nicDown+"sleep 30\n"+nicUp+nicUp, f.calls())
	})
	t.Run("before release", func(t *testing.T) {
		setNICDownTimings(t, 5*time.Second, 10*time.Millisecond)
		f := newNICDownFixture(t)
		s := &Server{}
		attack := nicDownCommand("mock0", "30s")
		require.NoError(t, s.applyNICDown(attack, Environment{AttackUid: testNICUID, Chaos: s, holdNICDown: true}))

		require.NoError(t, recoverNICDownExperiment(s, attack, testNICUID))
		s.ReleaseNICDown(testNICUID)
		requireProcessGone(t, attack.NICDownPid)
		f.requireStableCalls(t, nicUp)
	})
}

func TestNICDownRecoverIgnoresForeignPID(t *testing.T) {
	f := newNICDownFixture(t)
	other := exec.Command("/bin/sleep", "30")
	other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	require.NoError(t, other.Start())
	t.Cleanup(func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	})

	attack := nicDownCommand("mock0", "30s")
	attack.IPAddress = "192.0.2.1"
	attack.NICDownPid = int32(other.Process.Pid)
	require.NoError(t, recoverNICDownExperiment(&Server{}, attack, testNICUID))
	require.NoError(t, other.Process.Signal(syscall.Signal(0)), "recovery signaled an unrelated process")
	require.Equal(t, nicUp, f.calls())
}

func TestNICDownLaunchModes(t *testing.T) {
	setNICDownTimings(t, 5*time.Second, 10*time.Millisecond)
	t.Run("server", func(t *testing.T) {
		f := newNICDownFixture(t)
		s := newRunTestServer(t)
		uid, err := s.ExecuteAttack(NetworkAttack, nicDownCommand("mock0", "30s"), core.ServerMode)
		require.NoError(t, err)

		exp, err := s.expStore.FindByUid(context.Background(), uid)
		require.NoError(t, err)
		require.Equal(t, core.Success, exp.Status)
		stored, err := exp.GetRequestCommand()
		require.NoError(t, err)
		pid := stored.(*core.NetworkCommand).NICDownPid
		require.Positive(t, pid)
		f.requireStableCalls(t, "") // held until the HTTP layer releases it

		s.ReleaseNICDown(uid)
		f.waitCalls(t, nicDown+"sleep 30\n")
		require.NoError(t, s.RecoverAttack(uid))
		require.Equal(t, nicDown+"sleep 30\n"+nicUp, f.calls())
		requireProcessGone(t, pid)
		require.NoError(t, s.RecoverAttack(uid))
		exp, err = s.expStore.FindByUid(context.Background(), uid)
		require.NoError(t, err)
		require.Equal(t, core.Destroyed, exp.Status)
	})
	t.Run("command", func(t *testing.T) {
		f := newNICDownFixture(t)
		s := newRunTestServer(t)
		uid, err := s.ExecuteAttack(NetworkAttack, nicDownCommand("mock0", "30s"), core.CommandMode)
		require.NoError(t, err)
		f.waitCalls(t, nicDown+"sleep 30\n")
		require.NoError(t, s.RecoverAttack(uid))
		require.Equal(t, nicDown+"sleep 30\n"+nicUp, f.calls())
	})
}

func TestScheduledNICDownRecoversOnTimer(t *testing.T) {
	f := newNICDownFixture(t)
	s := newRunTestServer(t)
	attack := nicDownCommand("mock0", "300ms")
	attack.Schedule = "@every 1h"
	uid, err := s.ExecuteAttack(NetworkAttack, attack, core.ServerMode)
	require.NoError(t, err)
	entries := s.Cron.Entries()
	require.Len(t, entries, 1)

	// The mock sleep never returns, so the run finishes only if the attack
	// returns without waiting and the scheduler's recovery stops the helper.
	done := make(chan struct{})
	go func() {
		entries[0].Job.Run()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("scheduled network down run did not finish")
	}

	require.Equal(t, nicDown+"sleep 0.3\n"+nicUp, f.calls())
	history, err := s.ExpRun.ListByExperimentUID(context.Background(), uid)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, core.RunRecovered, history[0].Status, history[0].Message)
	stored, err := core.DecodeAttackConfig(core.NetworkAttack, history[0].RecoverCommand)
	require.NoError(t, err)
	requireProcessGone(t, stored.(*core.NetworkCommand).NICDownPid)
}

func TestParseIfconfigIPv4(t *testing.T) {
	for output, want := range map[string]string{
		"eth0: flags=4163<UP>\n        inet 10.0.0.2  netmask 255.255.255.0\n        inet6 fe80::1\n": "10.0.0.2",
		"eth0      Link encap:Ethernet\n          inet addr:10.0.0.3  Bcast:10.0.0.255\n":             "10.0.0.3",
		"eth0: flags=4163<UP>\n        inet6 fe80::1  prefixlen 64\n":                                 "",
	} {
		require.Equal(t, want, parseIfconfigIPv4([]byte(output)))
	}
}

func TestIsNICDownStopped(t *testing.T) {
	exit1 := exec.Command("/bin/sh", "-c", "exit 1").Run()
	exit143 := exec.Command("/bin/sh", "-c", "exit 143").Run()
	sigTerm := exec.Command("/bin/sh", "-c", "kill -TERM $$").Run()

	require.True(t, isNICDownStopped(true, exit1))
	require.True(t, isNICDownStopped(false, exit143))
	require.True(t, isNICDownStopped(false, sigTerm))
	require.False(t, isNICDownStopped(false, exit1))
}
