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
	"fmt"

	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

// ActiveDNS includes canceled schedules whose current run still owns a file.
// An idle schedule does not reserve files between runs.
func (e *experimentStore) ActiveDNS(ctx context.Context) ([]*core.Experiment, error) {
	var owners []*core.Experiment
	err := e.db.WithContext(ctx).
		Where("kind = ? AND action = ?", core.NetworkAttack, core.NetworkDNSAction).
		Where("status = ? OR network_pending = ? OR network_run <> ''", core.Success, true).
		Find(&owners).Error
	return owners, err
}

// SaveNetwork commits the experiment state and all its rule rows together.
// A nil change only records intent or the outcome of compensation.
func (e *experimentStore) SaveNetwork(ctx context.Context, exp *core.Experiment, change *core.NetworkRuleChange) error {
	return e.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if change != nil {
			if err := writeRules(tx, exp.Uid, change); err != nil {
				return err
			}
		}
		fields := []string{"Status", "Message", "NetworkPending", "NetworkRun"}
		if exp.Action == core.NetworkDNSAction {
			// A partial injection may leave only the hosts mapping to restore.
			fields = append(fields, "RecoverCommand", "ResolverOriginal")
		}
		result := tx.Model(exp).Select(fields).Updates(exp)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("network experiment %d no longer exists", exp.ID)
		}
		return nil
	})
}

func writeRules(tx *gorm.DB, uid string, change *core.NetworkRuleChange) error {
	if change.Remove {
		for _, model := range []any{&core.IptablesRule{}, &core.TCRule{}, &core.IPSetRule{}} {
			if err := tx.Unscoped().Where("experiment = ?", uid).Delete(model).Error; err != nil {
				return err
			}
		}
		return nil
	}
	if change.IPSet != nil {
		if err := tx.Create(change.IPSet).Error; err != nil {
			return err
		}
	}
	if len(change.Chains) != 0 {
		if err := tx.Create(&change.Chains).Error; err != nil {
			return err
		}
	}
	if change.TC != nil {
		return tx.Create(change.TC).Error
	}
	return nil
}
