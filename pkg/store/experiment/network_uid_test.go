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

package experiment

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/store/dbstore"
)

func TestNetworkUIDOwnership(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "uid.db")
	open := func() *experimentStore {
		db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
		require.NoError(t, err)
		conn, err := db.DB()
		require.NoError(t, err)
		conn.SetMaxOpenConns(1)
		t.Cleanup(func() { conn.Close() })
		return NewStore(&dbstore.DB{DB: db}).(*experimentStore)
	}
	store, other := open(), open()
	require.NoError(t, store.db.AutoMigrate(&core.IPSetRule{}, &core.IptablesRule{}, &core.TCRule{}))
	partition := func(uid string) *core.Experiment {
		return &core.Experiment{Uid: uid, Kind: core.NetworkAttack, Action: core.NetworkPartitionAction, Status: core.Created}
	}

	t.Run("concurrent reservation", func(t *testing.T) {
		start, result := make(chan struct{}), make(chan error, 2)
		for _, s := range []*experimentStore{store, other} {
			go func() {
				<-start
				result <- s.CreateIfAvailable(ctx, partition("concurrent"))
			}()
		}
		close(start)
		first, second := <-result, <-result
		if first != nil {
			first, second = second, first
		}
		require.NoError(t, first)
		require.ErrorContains(t, second, "already in use")
		var count int64
		require.NoError(t, store.db.Model(&core.Experiment{}).Where("uid = ?", "concurrent").Count(&count).Error)
		require.EqualValues(t, 1, count)
	})

	t.Run("completed history", func(t *testing.T) {
		old := partition("reuse")
		old.Status, old.RecoverCommand = core.Destroyed, "old"
		require.NoError(t, store.Set(ctx, old))
		current := partition(old.Uid)
		current.CreatedAt, current.Message = old.CreatedAt, "stale"
		require.NoError(t, store.CreateIfAvailable(ctx, current))
		require.NoError(t, store.UpdateByID(ctx, current.ID, core.Success, "", "new"))
		require.NoError(t, store.db.First(old, old.ID).Error)
		require.Equal(t, core.Destroyed, old.Status)
		require.Equal(t, "old", old.RecoverCommand)
		latest, err := store.FindByUid(ctx, old.Uid)
		require.NoError(t, err)
		require.Equal(t, current.ID, latest.ID)
		require.Empty(t, latest.Message)
		require.Equal(t, "new", latest.RecoverCommand)
	})

	for _, row := range []any{
		&core.Experiment{Uid: "scheduled", Kind: core.NetworkAttack, Status: core.Scheduled},
		&core.Experiment{Uid: "rollback", Kind: core.NetworkAttack, Status: core.Error, RecoverCommand: `{"action":"partition","rollback-failed":true}`},
		&core.Experiment{Uid: "pending", Kind: core.NetworkAttack, Status: core.Error, NetworkPending: true},
		&core.Experiment{Uid: "timer", Kind: core.NetworkAttack, Status: core.Destroyed, NetworkRun: "running"},
		&core.Experiment{Uid: "other", Kind: core.StressAttack, Status: core.Success},
		&core.IPSetRule{Experiment: "set"}, &core.IptablesRule{Experiment: "chains"}, &core.TCRule{Experiment: "tc"},
	} {
		require.NoError(t, store.db.Create(row).Error)
	}
	for _, uid := range []string{"rollback", "pending", "timer", "other", "set", "chains", "tc"} {
		require.ErrorContains(t, store.CreateIfAvailable(ctx, partition(uid)), "already in use", uid)
	}
	otherKind := &core.Experiment{Uid: "scheduled", Kind: core.StressAttack, Status: core.Created}
	require.ErrorContains(t, store.CreateIfAvailable(ctx, otherKind), "already in use")
}
