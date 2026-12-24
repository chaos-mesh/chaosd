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
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/joomcode/errorx"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/utils"
)

type recoveryStore struct {
	core.ExperimentStore
	exp     *core.Experiment
	updated bool
}

//revive:disable-next-line:var-naming Match the ExperimentStore interface.
func (s *recoveryStore) FindByUid(context.Context, string) (*core.Experiment, error) {
	return s.exp, nil
}

func (s *recoveryStore) UpdateByID(_ context.Context, _ uint, status, _, _ string) error {
	s.updated = true
	s.exp.Status = status
	return nil
}

func TestNonRecoverableAttackReturnsError(t *testing.T) {
	store := &recoveryStore{exp: &core.Experiment{Uid: "host-test", Kind: core.HostAttack, Status: core.Success}}
	server := &Server{expStore: store}
	err := server.RecoverAttack("host-test")
	if !errorx.IsOfType(err, core.ErrNonRecoverableAttack) {
		t.Fatalf("expected non-recoverable error, got %v", err)
	}
	if store.updated {
		t.Fatal("non-recoverable attack changed recorded status")
	}
}

// exitedPID returns the PID of a child process that has already exited and been reaped.
func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run helper process: %v", err)
	}
	return cmd.Process.Pid
}

func TestRecoverPortOccupiedWithExitedHelperProcess(t *testing.T) {
	config := core.NetworkCommand{
		CommonAttackConfig: core.CommonAttackConfig{Kind: core.NetworkAttack, Action: core.NetworkPortOccupiedAction},
		PortPid:            int32(exitedPID(t)),
	}
	store := &recoveryStore{exp: &core.Experiment{
		Uid:            "exited-helper",
		Kind:           config.AttackKind(),
		Status:         core.Success,
		RecoverCommand: config.RecoverData(),
	}}
	server := &Server{expStore: store}
	if err := server.RecoverAttack("exited-helper"); err != nil {
		t.Fatalf("recover with exited helper process: %v", err)
	}
	if store.exp.Status != core.Destroyed {
		t.Fatalf("experiment status %q, want %q", store.exp.Status, core.Destroyed)
	}
}

func TestRecoverDiskPayloadFile(t *testing.T) {
	for _, kind := range []string{core.DiskAttack, core.DiskServerAttack} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			// os.Remove fails for a non-empty directory, even for root.
			undeletable := filepath.Join(dir, "undeletable")
			if err := os.MkdirAll(filepath.Join(undeletable, "child"), 0700); err != nil {
				t.Fatal(err)
			}

			for _, tc := range []struct {
				name, path string
				fail       bool
			}{
				{"removed", filepath.Join(dir, "missing"), false},
				{"removal failure", undeletable, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					config := core.DiskAttackConfig{Kind: kind, Action: core.DiskWritePayloadAction, Path: tc.path}
					store := &recoveryStore{exp: &core.Experiment{
						Uid: "disk-payload", Kind: kind, Status: core.Success, RecoverCommand: config.RecoverData(),
					}}
					pool := utils.NewCommandPools(context.Background(), nil, 1)
					t.Cleanup(pool.Close)
					stopped := make(chan any, 1)
					pool.Start(utils.NewCommandRunner("sleep", []string{"10s"}).
						WithOutputHandler(func(_ []byte, err error, c chan any) { c <- err }, stopped))
					server := &Server{expStore: store, CmdPools: map[string]*utils.CommandPools{"disk-payload": pool}}
					err := server.RecoverAttack("disk-payload")
					if (err != nil) != tc.fail {
						t.Fatalf("recover error = %v, want failure %v", err, tc.fail)
					}
					select {
					case <-stopped:
					default:
						t.Fatal("recovery left the disk commands running")
					}

					want := core.Destroyed
					if tc.fail {
						want = core.Success
					}
					if store.exp.Status != want {
						t.Fatalf("experiment status %q, want %q", store.exp.Status, want)
					}
				})
			}
		})
	}
}
