// Copyright 2020 Chaos Mesh Authors.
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

// Package experiment persists experiment configurations and execution runs.
package experiment

import (
	"context"
	"encoding/json"
	"errors"

	perr "github.com/pkg/errors"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/store/dbstore"
)

func NewStore(db *dbstore.DB) core.ExperimentStore {
	db.AutoMigrate(&core.Experiment{})

	es := &experimentStore{db}

	return es
}

type experimentStore struct {
	db *dbstore.DB
}

func (e *experimentStore) List(_ context.Context) ([]*core.Experiment, error) {
	exps := make([]*core.Experiment, 0)
	if err := e.db.
		Order("created_at DESC").
		Find(&exps).
		Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, perr.WithStack(err)
	}

	return exps, nil
}

func (e *experimentStore) ListByLaunchMode(_ context.Context, mode string) ([]*core.Experiment, error) {
	exps := make([]*core.Experiment, 0)
	if err := e.db.
		Where("launch_mode = ?", mode).
		Order("created_at DESC").
		Find(&exps).
		Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, perr.WithStack(err)
	}

	return exps, nil
}

func (e *experimentStore) ListByStatus(_ context.Context, status string) ([]*core.Experiment, error) {
	exps := make([]*core.Experiment, 0)
	if err := e.db.
		Where("status = ?", status).
		Order("created_at DESC").
		Find(&exps).
		Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, perr.WithStack(err)
	}

	return exps, nil
}

func (e *experimentStore) ListByConditions(_ context.Context, conds *core.SearchCommand) ([]*core.Experiment, error) {
	if conds == nil {
		return nil, errors.New("conditions is required")
	}

	exps := make([]*core.Experiment, 0)

	db := e.db.Model(core.Experiment{})

	if conds.Offset > 0 {
		db = db.Offset(int(conds.Offset))
	}

	if conds.Limit > 0 {
		db = db.Limit(int(conds.Limit))
	}

	if !conds.All {
		if len(conds.Kind) > 0 {
			db = db.Where("kind = ?", conds.Kind)
		}

		if len(conds.Status) > 0 {
			db = db.Where("status = ?", conds.Status)
		}
	}

	order := "created_at"
	if !conds.Asc {
		order += " DESC"
	}

	if err := db.
		Order(order).
		Find(&exps).
		Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, perr.WithStack(err)
	}

	return exps, nil
}

//revive:disable-next-line:var-naming Preserve the ExperimentStore interface.
func (e *experimentStore) FindByUid(_ context.Context, uid string) (*core.Experiment, error) {
	exps := make([]*core.Experiment, 0)
	if err := e.db.
		Where("uid = ?", uid).
		Order("created_at DESC, id DESC").
		Find(&exps).
		Error; err != nil {
		return nil, perr.WithStack(err)
	}

	if len(exps) > 0 {
		return exps[0], nil
	}

	return nil, gorm.ErrRecordNotFound
}

func (e *experimentStore) Set(_ context.Context, exp *core.Experiment) error {
	return e.db.Model(core.Experiment{}).Save(exp).Error
}

func (e *experimentStore) Update(_ context.Context, uid, status, msg string, command string) error {
	return e.db.
		Model(core.Experiment{}).
		Where("uid = ?", uid).
		Updates(core.Experiment{Status: status, Message: msg, RecoverCommand: command}).
		Error
}

// CreateIfAvailable reserves a UID while a network experiment may still use it.
// Insert first so SQLite serializes competing writers before we check ownership.
// The uncommitted row is invisible to other connections and rolled back on conflict.
func (e *experimentStore) CreateIfAvailable(ctx context.Context, exp *core.Experiment) error {
	return e.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(exp).Error; err != nil {
			return err
		}
		existing := tx.Where("uid = ? AND id <> ?", exp.Uid, exp.ID)
		if exp.Kind != core.NetworkAttack {
			existing = existing.Where("kind = ?", core.NetworkAttack)
		}
		var prior []core.Experiment
		if err := existing.Find(&prior).Error; err != nil {
			return err
		}
		conflict := core.ErrAttackConfigValidation.New("experiment UID %q is already in use", exp.Uid)
		for _, previous := range prior {
			if previous.NetworkPending || previous.NetworkRun != "" ||
				previous.Status == core.Created || previous.Status == core.Scheduled || previous.Status == core.Success {
				return conflict
			}
			// Older failed rollbacks only marked the recovery snapshot.
			if previous.Kind == core.NetworkAttack && previous.Status == core.Error {
				var cmd core.NetworkCommand
				if json.Unmarshal([]byte(previous.RecoverCommand), &cmd) == nil && cmd.RollbackFailed {
					return conflict
				}
			}
		}
		// Rule rows are keyed by UID and can outlive their parent (e.g. a canceled schedule).
		if len(prior) == 0 && !exp.UsesNetworkRules() {
			return nil
		}
		for _, rule := range []any{&core.IPSetRule{}, &core.IptablesRule{}, &core.TCRule{}} {
			var count int64
			if err := tx.Model(rule).Where("experiment = ?", exp.Uid).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return conflict
			}
		}
		return nil
	})
}

func (e *experimentStore) UpdateByID(ctx context.Context, id uint, status, msg, command string) error {
	q := e.db.WithContext(ctx).Model(&core.Experiment{}).Where("id = ?", id)
	if status == core.Error {
		// An immediate attack may have finalized its failure under the rule
		// lock. Its caller must not overwrite a subsequent recovery.
		q = q.Where("status = ?", core.Created)
	}
	return q.Updates(map[string]any{"status": status, "message": msg, "recover_command": command}).Error
}
