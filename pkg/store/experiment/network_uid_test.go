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

func TestExperimentUIDUniqueness(t *testing.T) {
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
	exp := func(uid, kind string) *core.Experiment {
		return &core.Experiment{Uid: uid, Kind: kind, Status: core.Created}
	}

	t.Run("concurrent reservation", func(t *testing.T) {
		start, result := make(chan struct{}), make(chan error, 2)
		for _, s := range []*experimentStore{store, other} {
			go func() {
				<-start
				result <- s.CreateIfAvailable(ctx, exp("concurrent", core.NetworkAttack))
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

	t.Run("completed history allows reuse", func(t *testing.T) {
		old := exp("reuse", core.NetworkAttack)
		old.Status, old.RecoverCommand = core.Destroyed, "old"
		require.NoError(t, store.Set(ctx, old))
		current := exp(old.Uid, core.NetworkAttack)
		require.NoError(t, store.CreateIfAvailable(ctx, current))
		require.NoError(t, store.UpdateByID(ctx, current.ID, core.Success, "", "new"))
		latest, err := store.FindByUid(ctx, old.Uid)
		require.NoError(t, err)
		require.Equal(t, current.ID, latest.ID)
		require.Equal(t, "new", latest.RecoverCommand)
	})

	for _, row := range []*core.Experiment{
		{Uid: "scheduled", Kind: core.NetworkAttack, Status: core.Scheduled},
		{Uid: "stress-active", Kind: core.StressAttack, Status: core.Success},
		{Uid: "errored", Kind: core.StressAttack, Status: core.Error},
	} {
		require.NoError(t, store.db.Create(row).Error)
	}
	require.ErrorContains(t, store.CreateIfAvailable(ctx, exp("scheduled", core.StressAttack)), "already in use")
	require.ErrorContains(t, store.CreateIfAvailable(ctx, exp("stress-active", core.StressAttack)), "already in use")
	require.ErrorContains(t, store.CreateIfAvailable(ctx, exp("stress-active", core.NetworkAttack)), "already in use")
	require.NoError(t, store.CreateIfAvailable(ctx, exp("errored", core.StressAttack)))
}
