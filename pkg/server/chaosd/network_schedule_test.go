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
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type failOnRecovery struct{ *recordingDaemon }

func (d failOnRecovery) SetTcs(ctx context.Context, req *pb.TcsRequest) (*emptypb.Empty, error) {
	if len(d.chains) == 0 {
		d.failTC = 1
	}
	return d.recordingDaemon.SetTcs(ctx, req)
}

func TestNetworkScheduledRecoveryFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.db")
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, path, d)
	cmd := testPartition()
	cmd.Schedule, cmd.Duration = "@every 1h", "1ms"
	uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.NoError(t, err)
	s.svr = failOnRecovery{d}
	job := s.Cron.Entries()[0].Job
	job.Run()
	run, err := s.ExpRun.ListByExperimentUID(t.Context(), uid)
	require.NoError(t, err)
	require.Len(t, run, 1)
	require.Equal(t, core.RunFailed, run[0].Status)
	require.Empty(t, s.Cron.Entries())
	exp, err := s.expStore.FindByUid(t.Context(), uid)
	require.NoError(t, err)
	require.Equal(t, core.Error, exp.Status)
	require.Len(t, d.chains, 2)

	// A queued tick must not duplicate the original chains.
	job.Run()
	require.Len(t, d.chains, 2)
	s, _ = openNetworkServer(t, path, d)
	require.NoError(t, s.RecoverAttack(uid))
	require.Empty(t, d.chains)
	rows, err := s.iptablesRule.FindByExperiment(t.Context(), uid)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestNetworkScheduledRecoveryReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.db")
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, path, d)
	cmd := testPartition()
	cmd.Schedule, cmd.Duration = "@every 1h", "1ms"
	uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.NoError(t, err)
	// Reject both the timer's intent and its attempt to record the failure.
	require.NoError(t, db.Exec(`CREATE TEMP TRIGGER reject_recovery BEFORE UPDATE ON experiments
		WHEN OLD.network_run <> '' AND OLD.network_pending = 0
		BEGIN SELECT RAISE(ABORT, 'write denied'); END`).Error)
	s.Cron.Entries()[0].Job.Run()
	require.Empty(t, s.Cron.Entries())
	require.Len(t, d.chains, 2)
	s, _ = openNetworkServer(t, path, d)
	require.NoError(t, s.RecoverAttack(uid))
	require.Empty(t, d.chains)
}

func TestNetworkCancelDuringRun(t *testing.T) {
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	cmd := testPartition()
	cmd.Schedule, cmd.Duration = "@every 1h", "1h"
	uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.NoError(t, err)
	exp, err := s.expStore.FindByUid(t.Context(), uid)
	require.NoError(t, err)
	run := exp.NewRun()
	require.NoError(t, s.ExpRun.NewRun(t.Context(), run))
	factory := scheduledRunFuncs(NetworkAttack, exp, s.newEnvironment(uid))
	funcs, err := factory(run, func(data string) error { run.RecoverCommand = data; return nil })
	require.NoError(t, err)
	require.NoError(t, funcs.Attack())
	require.NoError(t, s.RecoverAttack(uid))
	require.Empty(t, s.Cron.Entries())
	require.Len(t, d.chains, 2)

	d.failTC = 1
	require.Error(t, funcs.Recover())
	require.NoError(t, s.RecoverAttack(uid))
	require.Empty(t, d.chains)
	// Delayed callbacks cannot remove rules belonging to a reused UID.
	next := testPartition()
	next.UID = uid
	_, err = s.ExecuteAttack(NetworkAttack, next, core.ServerMode)
	require.NoError(t, err)
	require.NoError(t, funcs.Recover())
	require.Len(t, d.chains, 2)
}

func TestNetworkInterruptedReservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.db")
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, path, d)
	cmd := testPartition()
	cmd.UID = uuid.NewString()
	exp := &core.Experiment{
		Uid: cmd.UID, Kind: core.NetworkAttack, Action: cmd.Action,
		Status: core.Created, RecoverCommand: cmd.RecoverData(), LaunchMode: core.CommandMode,
	}
	// The CLI exited after reserving the UID but before touching the host.
	require.NoError(t, s.expStore.CreateIfAvailable(t.Context(), exp))
	conn, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	s, _ = openNetworkServer(t, path, d)
	s.svr = nil // Releasing the reservation must not rewrite live rules.
	require.NoError(t, s.RecoverAttack(cmd.UID))
	previous, err := s.expStore.FindByUid(t.Context(), cmd.UID)
	require.NoError(t, err)
	require.Equal(t, core.Destroyed, previous.Status)

	// An in-flight worker must not inject after cancellation or UID reuse.
	env := s.newEnvironment(cmd.UID)
	env.experimentID = exp.ID
	require.Error(t, NetworkAttack.Attack(cmd, env))
	s.svr = d
	_, err = s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.NoError(t, err)
	require.Error(t, NetworkAttack.Attack(cmd, env))
	require.Len(t, d.chains, 2)
}

func TestNetworkActiveUID(t *testing.T) {
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	a := testPartition()
	a.UID = uuid.NewString()
	uid, err := s.ExecuteAttack(NetworkAttack, a, core.CommandMode)
	require.NoError(t, err)
	first, err := s.expStore.FindByUid(t.Context(), uid)
	require.NoError(t, err)
	_, err = s.ExecuteAttack(NetworkAttack, a, core.ServerMode)
	require.Error(t, err)
	require.Len(t, d.chains, 2)
	require.NoError(t, s.RecoverAttack(uid))
	_, err = s.ExecuteAttack(NetworkAttack, a, core.ServerMode)
	require.NoError(t, err)
	all, err := s.expStore.List(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.Equal(t, first.ID, all[1].ID)
	require.Equal(t, core.Destroyed, all[1].Status)
}
