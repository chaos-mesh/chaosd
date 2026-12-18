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
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/store/dbstore"
)

func TestExperimentOrderingAndScheduledSearch(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "experiments.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	store := NewStore(&dbstore.DB{DB: db})
	runs := NewRunStore(&dbstore.DB{DB: db})
	ctx := context.Background()
	// The clock moved backwards before the last insert. Lists remain chronological.
	var newest *core.Experiment
	for _, sec := range []int64{1, 3, 2} {
		exp := &core.Experiment{Uid: "same-uid", CreatedAt: time.Unix(sec, 0), Status: core.Scheduled, LaunchMode: core.ServerMode}
		if err := store.Set(ctx, exp); err != nil {
			t.Fatal(err)
		}
		newest = exp
	}
	other := &core.Experiment{Uid: "other", CreatedAt: time.Unix(4, 0), Status: core.Success, LaunchMode: core.CommandMode}
	if err := store.Set(ctx, other); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		get  func() ([]*core.Experiment, error)
		want []int64
	}{
		{"all", func() ([]*core.Experiment, error) { return store.List(ctx) }, []int64{4, 3, 2, 1}},
		{"launch-mode", func() ([]*core.Experiment, error) { return store.ListByLaunchMode(ctx, core.ServerMode) }, []int64{3, 2, 1}},
		{"status", func() ([]*core.Experiment, error) { return store.ListByStatus(ctx, core.Scheduled) }, []int64{3, 2, 1}},
		{"scheduled-search", func() ([]*core.Experiment, error) {
			return store.ListByConditions(ctx, &core.SearchCommand{Status: core.Scheduled})
		}, []int64{3, 2, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.get()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d rows, want %d", len(got), len(tc.want))
			}
			for i, want := range tc.want {
				if got[i].CreatedAt.Unix() != want {
					t.Errorf("row %d timestamp = %d, want %d", i, got[i].CreatedAt.Unix(), want)
				}
			}
		})
	}
	t.Run("duplicate-uid-newest", func(t *testing.T) {
		got, err := store.FindByUid(ctx, "same-uid")
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != newest.ID {
			t.Fatalf("got ID %d, want newest ID %d", got.ID, newest.ID)
		}
	})
	for _, sec := range []int64{1, 3, 2} {
		if err := runs.NewRun(ctx, &core.ExperimentRun{UID: time.Unix(sec, 0).String(), ExperimentID: newest.ID, StartAt: time.Unix(sec, 0)}); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := runs.LatestRun(ctx, newest.ID)
	if err != nil || latest == nil || latest.StartAt.Unix() != 2 {
		t.Errorf("latest inserted run = %v, %v", latest, err)
	}
	if err := runs.NewRun(ctx, &core.ExperimentRun{UID: "unrelated", ExperimentID: other.ID, StartAt: time.Unix(4, 0)}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		get  func() ([]*core.ExperimentRun, error)
	}{
		{"runs-by-id", func() ([]*core.ExperimentRun, error) { return runs.ListByExperimentID(ctx, newest.ID) }},
		{"runs-by-uid", func() ([]*core.ExperimentRun, error) { return runs.ListByExperimentUID(ctx, "same-uid") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.get()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 3 {
				t.Fatalf("got %d runs", len(got))
			}
			for i, want := range []int64{3, 2, 1} {
				if got[i].StartAt.Unix() != want {
					t.Errorf("run %d timestamp = %d, want %d", i, got[i].StartAt.Unix(), want)
				}
				if got[i].Experiment.ID != newest.ID {
					t.Errorf("run %d missing associated experiment", i)
				}
			}
		})
	}
}

func TestStoreSchemaMigration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "schema.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE experiment_runs (
		id integer PRIMARY KEY, uid text, start_at datetime, finished_at datetime,
		status text, message text, experiment_id integer)`).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store := NewStore(&dbstore.DB{DB: db})
	exp := &core.Experiment{Uid: "migration-test", Kind: core.StressAttack, RecoverCommand: `{"kind":"stress","action":"cpu"}`}
	if err := store.Set(ctx, exp); err != nil {
		t.Fatal(err)
	}
	started, finished := time.Unix(10, 0).UTC(), time.Unix(20, 0).UTC()
	if err := db.Exec("INSERT INTO experiment_runs (uid, status, message, start_at, finished_at, experiment_id) VALUES (?, ?, ?, ?, ?, ?)",
		"old-run", core.RunRecovered, "historic message", started, finished, exp.ID).Error; err != nil {
		t.Fatal(err)
	}
	runs := NewRunStore(&dbstore.DB{DB: db})
	old, err := runs.ListByExperimentID(ctx, exp.ID)
	if err != nil || len(old) != 1 || old[0].RecoverCommand != "" || old[0].Status != core.RunRecovered {
		t.Fatalf("old run after migration: %v, %v", old, err)
	}
	if old[0].UID != "old-run" || old[0].Message != "historic message" || !old[0].StartAt.Equal(started) || !old[0].FinishedAt.Equal(finished) {
		t.Fatalf("migration changed historical fields: %+v", old[0])
	}
	run := exp.NewRun()
	if err := runs.NewRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := runs.Update(ctx, run.UID, core.RunFailed, "preserved failure"); err != nil {
		t.Fatal(err)
	}
	snapshots := runs.(core.RunRecoveryStore)
	command := `{"kind":"stress","action":"cpu","stress-ng-pid":12345}`
	if err := snapshots.SaveRecovery(ctx, run.UID, command); err != nil {
		t.Fatal(err)
	}
	if err := snapshots.SaveRecovery(ctx, "missing-run", command); err == nil {
		t.Fatal("snapshot save ignored a missing run")
	}
	latest, err := runs.LatestRun(ctx, exp.ID)
	if err != nil || latest.RecoverCommand != command || latest.Status != core.RunFailed || latest.Message != "preserved failure" {
		t.Fatalf("snapshot update changed state: %v, %v", latest, err)
	}
	encoded, err := json.Marshal(latest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "12345") || strings.Contains(string(encoded), "RecoverCommand") {
		t.Fatalf("run snapshot leaked into JSON: %s", encoded)
	}
	if err := db.AutoMigrate(&core.IPSetRule{}, &core.IptablesRule{}, &core.TCRule{}); err != nil {
		t.Fatal(err)
	}
}

func TestRunStoreMigrationFailureStopsNewRuns(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "readonly.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Exec("PRAGMA query_only = ON").Error; err != nil {
		t.Fatal(err)
	}
	runs := NewRunStore(&dbstore.DB{DB: db})
	if err := db.Exec("PRAGMA query_only = OFF").Error; err != nil {
		t.Fatal(err)
	}
	if err := runs.NewRun(context.Background(), (&core.Experiment{}).NewRun()); err == nil {
		t.Fatal("migration failure was ignored")
	}
}
