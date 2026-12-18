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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/emptypb"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestNetworkRecoveryRollback(t *testing.T) {
	for _, tc := range []struct {
		action  string
		failure string
	}{
		{core.NetworkPartitionAction, "TC replay failed"},
		{core.NetworkDelayAction, "TC delete failed"},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			d := &recordingDaemon{}
			s, db := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
			a := testPartition()
			a.Action, a.IPProtocol, a.AcceptTCPFlags = tc.action, "tcp", "SYN,ACK SYN"
			if a.Action == core.NetworkDelayAction {
				// A filtered delay has rows in all three rule tables.
				a.Latency = "10ms"
			}
			a.CompleteDefaults()
			uid, err := s.ExecuteAttack(NetworkAttack, a, core.CommandMode)
			require.NoError(t, err)
			b := core.NewNetworkCommand()
			b.Action, b.Device, b.Percent = core.NetworkLossAction, "test1", "1"
			b.CompleteDefaults()
			_, err = s.ExecuteAttack(NetworkAttack, b, core.ServerMode)
			require.NoError(t, err)
			chains, tcs := d.chains, d.tcs
			require.NotEmpty(t, chains)
			require.NotEmpty(t, tcs)

			if a.Action == core.NetworkDelayAction {
				require.NoError(t, db.Exec(`CREATE TRIGGER fail_delete BEFORE DELETE ON tc_rules
					BEGIN SELECT RAISE(ABORT, 'TC delete failed'); END`).Error)
			} else {
				d.failTC = 1
			}
			require.ErrorContains(t, s.RecoverAttack(uid), tc.failure)
			assert.Equal(t, chains, d.chains)
			assert.Equal(t, tcs, d.tcs)
			var rows core.IptablesRuleList
			require.NoError(t, db.Order("id").Find(&rows).Error)
			assert.Equal(t, chains, rows.ToChains())
			sets, err := s.ipsetRule.FindByExperiment(t.Context(), uid)
			require.NoError(t, err)
			assert.Len(t, sets, 1)
			var saved core.TCRuleList
			require.NoError(t, db.Order("id").Find(&saved).Error)
			stored, err := saved.ToTCs()
			require.NoError(t, err)
			assert.Equal(t, tcs, stored)

			require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS fail_delete").Error)
			require.NoError(t, s.RecoverAttack(uid))
			require.Empty(t, d.chains)
			require.Equal(t, tcs[len(tcs)-1:], d.tcs)
		})
	}
}

type readOnlyAfterApply struct {
	*recordingDaemon
	db *gorm.DB
}

func (d *readOnlyAfterApply) SetTcs(ctx context.Context, req *pb.TcsRequest) (*emptypb.Empty, error) {
	resp, err := d.recordingDaemon.SetTcs(ctx, req)
	if err == nil {
		// Refuse all subsequent writes, including recording the failed rollback.
		d.failTC = 1
		err = d.db.Exec("PRAGMA query_only = ON").Error
	}
	return resp, err
}

func TestNetworkRetryAfterWriteFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.db")
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, path, d)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	a := core.NewNetworkCommand()
	a.Action, a.Device, a.Latency = core.NetworkDelayAction, "test1", "10ms"
	a.CompleteDefaults()
	_, err = s.ExecuteAttack(NetworkAttack, a, core.CommandMode)
	require.NoError(t, err)
	tcs := d.tcs
	require.Len(t, tcs, 1)

	s.svr = &readOnlyAfterApply{d, db}
	uid, err := s.ExecuteAttack(NetworkAttack, testPartition(), core.ServerMode)
	require.ErrorContains(t, err, "readonly")
	require.ErrorContains(t, err, "TC replay failed")
	require.Empty(t, d.tcs)
	require.NoError(t, sqlDB.Close())

	s, _ = openNetworkServer(t, path, d)
	// A retry must use the current rules, including C added after the failure.
	c := core.NewNetworkCommand()
	c.Action, c.Device, c.Percent = core.NetworkLossAction, "test2", "1"
	c.CompleteDefaults()
	_, err = s.ExecuteAttack(NetworkAttack, c, core.CommandMode)
	require.NoError(t, err)
	require.Len(t, d.tcs, 2)
	require.Equal(t, tcs[0], d.tcs[0])
	current := d.tcs
	require.NoError(t, s.RecoverAttack(uid))
	require.Equal(t, current, d.tcs)
	require.Empty(t, d.chains)
	require.NoError(t, s.RecoverAttack(uid))
	require.Equal(t, current, d.tcs)
	exp, err := s.expStore.FindByUid(t.Context(), uid)
	require.NoError(t, err)
	require.Equal(t, core.Destroyed, exp.Status)
	require.False(t, exp.NetworkPending)
}

func TestNetworkIntentRequired(t *testing.T) {
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	require.NoError(t, db.Exec(`CREATE TRIGGER deny_intent BEFORE UPDATE ON experiments
		WHEN NEW.network_pending = 1 BEGIN SELECT RAISE(ABORT, 'intent denied'); END`).Error)
	s.svr = nil // Any daemon call before a durable intent fails the test.
	_, err := s.ExecuteAttack(NetworkAttack, testPartition(), core.ServerMode)
	require.ErrorContains(t, err, "intent denied")
}

func TestNetworkRemoveIncompleteLegacy(t *testing.T) {
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	a := testPartition()
	uid, err := s.ExecuteAttack(NetworkAttack, a, core.CommandMode)
	require.NoError(t, err)
	b := core.NewNetworkCommand()
	b.Action, b.Device, b.Latency = core.NetworkDelayAction, "test1", "10ms"
	b.CompleteDefaults()
	_, err = s.ExecuteAttack(NetworkAttack, b, core.CommandMode)
	require.NoError(t, err)
	expected := d.tcs
	require.NoError(t, db.Exec("UPDATE iptables_rules SET target = '', name = 'unmatched'").Error)
	d.failTC = 1
	require.ErrorContains(t, s.RecoverAttack(uid), "cannot reconstruct")
	require.Equal(t, expected, d.tcs)
	require.NoError(t, s.RecoverAttack(uid))
	require.Equal(t, expected, d.tcs)
	require.Empty(t, d.chains)
}
