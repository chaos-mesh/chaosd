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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	perrors "github.com/pingcap/errors"
	"github.com/pingcap/log"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

// nicDownMarker is the helper's $0. Recovery checks it, together with the
// experiment UID, before signaling a persisted PID that may have been reused.
const nicDownMarker = "chaosd-network-down"

// nicDownScript runs in its own session so neither Ctrl+C nor the exit of
// Chaosd interrupts the restoration. It first waits until Chaosd releases
// stdin or the gate times out, which lets a server send its HTTP response
// before the interface carrying it goes down.
//
// Recovery sends SIGTERM to the helper. Bash runs the trap only after a
// foreground ifconfig finishes, so a pending `down` cannot land after the
// recovery `up`. The trap reaps sleep itself and leaves no orphan behind.
//
// Arguments: $1 device, $2 address, $3 seconds, $4 gate timeout, $5 UID.
const nicDownScript = `sleep_pid=""
trap '[ -n "$sleep_pid" ] && kill "$sleep_pid" 2>/dev/null; wait; exit 143' TERM
read -r -t "$4" _ || true
ifconfig "$1" down || exit 1
sleep "$3" & sleep_pid=$!; wait "$sleep_pid"; sleep_pid=""
trap - TERM
ifconfig "$1" "$2" up`

const nicDownArgs = 9 // bash -c script marker device address duration timeout uid

var (
	// nicDownGateTimeout bounds how long a held helper waits for release.
	// It stays below the 5s request timeout used by Chaos Mesh.
	nicDownGateTimeout = 2 * time.Second
	// nicDownSettle gives a flushed response time to leave the interface queue.
	nicDownSettle = 200 * time.Millisecond
	// nicDownStopTimeout bounds how long recovery waits after SIGTERM
	// and again after the SIGKILL fallback.
	nicDownStopTimeout = 3 * time.Second
)

type nicDownHelper struct {
	pid     int
	release func()
	done    chan struct{}
	stopped atomic.Bool
}

// nicDownHelpers tracks helpers started by this process so recovery and
// release can reach them. Helpers do not survive restarts in this table;
// recovery then falls back to the persisted PID.
type nicDownHelpers struct {
	mu      sync.Mutex
	helpers map[string]*nicDownHelper
}

func (h *nicDownHelpers) put(uid string, helper *nicDownHelper) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.helpers == nil {
		h.helpers = make(map[string]*nicDownHelper)
	}
	h.helpers[uid] = helper
}

func (h *nicDownHelpers) get(uid string) *nicDownHelper {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.helpers[uid]
}

func (h *nicDownHelpers) remove(uid string, helper *nicDownHelper) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.helpers[uid] == helper {
		delete(h.helpers, uid)
	}
}

// applyNICDown checks the request and the interface synchronously, then
// starts the helper without waiting for the duration to pass.
func (s *Server) applyNICDown(attack *core.NetworkCommand, env Environment) error {
	attack.NICDownPid = 0
	duration, err := attack.NICDownDuration()
	if err != nil {
		return err
	}
	if err := s.getNICIP(attack); err != nil {
		return perrors.WithStack(err)
	}
	return s.startNICDown(attack, duration, env.AttackUid, env.holdNICDown)
}

func (s *Server) startNICDown(attack *core.NetworkCommand, duration, uid string, hold bool) error {
	timeout := strconv.FormatFloat(nicDownGateTimeout.Seconds(), 'f', -1, 64)
	cmd := exec.Command("bash", "-c", nicDownScript, nicDownMarker, attack.Device, attack.IPAddress, duration, timeout, uid)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	release := func() {}
	if hold {
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return perrors.WithStack(err)
		}
		var once sync.Once
		release = func() { once.Do(func() { _ = stdin.Close() }) }
	}
	if err := cmd.Start(); err != nil {
		return perrors.WithStack(err)
	}

	helper := &nicDownHelper{pid: cmd.Process.Pid, release: release, done: make(chan struct{})}
	s.nicDown.put(uid, helper)
	device := attack.Device
	go func() {
		// Reap the helper so a long-running server does not collect zombies.
		err := cmd.Wait()
		s.nicDown.remove(uid, helper)
		close(helper.done)
		if err == nil {
			return
		}
		if isNICDownStopped(helper.stopped.Load(), err) {
			log.Info("network down helper stopped", zap.String("uid", uid), zap.String("device", device),
				zap.Int("pid", helper.pid), zap.Error(err))
			return
		}
		log.Error("network down helper failed", zap.String("uid", uid), zap.String("device", device),
			zap.Int("pid", helper.pid), zap.Error(err))
	}()

	attack.NICDownPid = int32(helper.pid)
	log.Info("started network down helper", zap.String("uid", uid), zap.String("device", attack.Device),
		zap.String("duration", duration), zap.Int("pid", helper.pid), zap.Bool("held", hold))
	return nil
}

// ReleaseNICDown lets a held network down helper continue after a short
// settle delay. Call it once the HTTP response has been flushed. Unknown
// UIDs and helpers that were not held are ignored.
func (s *Server) ReleaseNICDown(uid string) {
	if helper := s.nicDown.get(uid); helper != nil {
		time.AfterFunc(nicDownSettle, helper.release)
	}
}

// stopNICDown stops a pending helper and waits until it has exited, so a
// pending `ifconfig down` cannot land after the recovery `up`. A PID that no
// longer belongs to the helper of uid is never signaled.
func (s *Server) stopNICDown(uid string, pid int) error {
	if pid <= 0 {
		return nil
	}
	helper := s.nicDown.get(uid)
	if helper != nil && helper.pid != pid {
		helper = nil
	}
	if !isNICDownHelper(pid, uid) {
		return nil
	}
	if helper != nil {
		helper.stopped.Store(true)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return perrors.Annotatef(err, "stop network down helper %d", pid)
	}
	if !waitNICDownExit(pid, uid) {
		log.Warn("network down helper ignored SIGTERM, killing its process group", zap.String("uid", uid), zap.Int("pid", pid))
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return perrors.Annotatef(err, "kill network down helper %d", pid)
		}
		if !waitNICDownExit(pid, uid) {
			return perrors.Errorf("network down helper %d did not exit", pid)
		}
	}
	if helper != nil {
		select {
		case <-helper.done:
		case <-time.After(nicDownStopTimeout):
		}
	}
	return nil
}

// isNICDownStopped reports whether a helper exit error corresponds to an
// intentional recovery stop, either initiated by this process or via SIGTERM
// from another process such as CLI recovery.
func isNICDownStopped(stopped bool, err error) bool {
	if stopped {
		return true
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	if exitErr.ExitCode() == 143 {
		return true
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGTERM {
		return true
	}
	return false
}

// waitNICDownExit polls until pid is no longer a live helper for uid. An
// exited, reaped, zombie or reused PID all stop matching.
func waitNICDownExit(pid int, uid string) bool {
	deadline := time.Now().Add(nicDownStopTimeout)
	for isNICDownHelper(pid, uid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// isNICDownHelper reports whether pid is a live helper leading its own
// session for uid. Zombies have an empty cmdline and do not match.
func isNICDownHelper(pid int, uid string) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	if len(args) != nicDownArgs || args[3] != nicDownMarker || args[nicDownArgs-1] != uid {
		return false
	}
	pgid, err := syscall.Getpgid(pid)
	return err == nil && pgid == pid
}

func runIfconfig(args ...string) error {
	if output, err := exec.Command("ifconfig", args...).CombinedOutput(); err != nil {
		return perrors.Annotatef(err, "ifconfig %s: %s", strings.Join(args, " "), strings.TrimSpace(string(output)))
	}
	return nil
}

// parseIfconfigIPv4 returns the first IPv4 address in ifconfig output. It
// accepts both "inet 192.0.2.1" and the older "inet addr:192.0.2.1" format.
func parseIfconfigIPv4(output []byte) string {
	for line := range strings.SplitSeq(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "inet" {
			return strings.TrimPrefix(fields[1], "addr:")
		}
	}
	return ""
}
