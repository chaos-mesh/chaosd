// Copyright 2021 Chaos Mesh Authors.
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
	"errors"

	perr "github.com/pkg/errors"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/store/dbstore"
)

func NewRunStore(db *dbstore.DB) core.ExperimentRunStore {
	return &experimentRunStore{db: db, migrationErr: db.AutoMigrate(&core.ExperimentRun{})}
}

type experimentRunStore struct {
	db           *dbstore.DB
	migrationErr error
}

func (store *experimentRunStore) ListByExperimentID(_ context.Context, id uint) ([]*core.ExperimentRun, error) {
	runs := make([]*core.ExperimentRun, 0)
	if err := store.db.
		Preload("Experiment").
		Order("start_at DESC").
		Find(&runs, "experiment_id = ?", id).
		Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, perr.WithStack(err)
	}

	return runs, nil
}

func (store *experimentRunStore) ListByExperimentUID(_ context.Context, uid string) ([]*core.ExperimentRun, error) {
	runs := make([]*core.ExperimentRun, 0)
	if err := store.db.
		Joins("Experiment").
		Where("experiment.uid = ?", uid).
		Order("start_at DESC").
		Find(&runs).
		Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, perr.WithStack(err)
	}

	return runs, nil
}

func (store *experimentRunStore) LatestRun(_ context.Context, id uint) (*core.ExperimentRun, error) {
	run := &core.ExperimentRun{}
	if err := store.db.
		Preload("Experiment").
		Order("start_at DESC").
		First(&run, "experiment_id = ?", id).
		Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, perr.WithStack(err)
	}

	return run, nil
}

func (store *experimentRunStore) NewRun(_ context.Context, expRun *core.ExperimentRun) error {
	if store.migrationErr != nil {
		return perr.Wrap(store.migrationErr, "migrate experiment runs")
	}
	return store.db.Model(core.ExperimentRun{}).Save(expRun).Error
}

func (store *experimentRunStore) SaveRecovery(ctx context.Context, runUID, command string) error {
	if store.migrationErr != nil {
		return perr.Wrap(store.migrationErr, "migrate experiment runs")
	}
	result := store.db.WithContext(ctx).
		Model(&core.ExperimentRun{}).
		Where("uid = ?", runUID).
		Update("recover_command", command)
	if result.Error != nil {
		return perr.WithStack(result.Error)
	}
	if result.RowsAffected != 1 {
		return perr.Errorf("save recovery for run %s affected %d rows", runUID, result.RowsAffected)
	}
	return nil
}

func (store *experimentRunStore) Update(_ context.Context, runUID string, status string, message string) error {
	return store.db.
		Model(core.ExperimentRun{}).
		Where("uid = ?", runUID).
		Updates(core.Experiment{Status: status, Message: message}).
		Error
}
