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

// Package chaosd executes fault injection and recovery and manages experiment state.
package chaosd

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"
	"github.com/pingcap/log"
	perr "github.com/pkg/errors"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/scheduler"
)

type Environment struct {
	//revive:disable-next-line:var-naming Preserve the public attack environment field.
	AttackUid string
	Chaos     *Server
}

type AttackType interface {
	// Attack may add PIDs or original state to options for recovery.
	// For immediate attacks, ExecuteAttack persists the updated recovery data even if Attack returns an error.
	// Scheduled attacks publish an independent recovery snapshot for each run.
	Attack(options core.AttackConfig, env Environment) error
	// Recover can get marshaled options data from experiment and recover it.
	Recover(experiment core.Experiment, env Environment) error
}

func (s *Server) newEnvironment(uid string) Environment {
	return Environment{
		AttackUid: uid,
		Chaos:     s,
	}
}

type earlyRecoveryAttack interface {
	attackWithRecovery(core.AttackConfig, Environment, func()) error
}

// ExecuteAttack creates an experiment and runs the attack immediately if options.Cron() is empty.
// Otherwise, it schedules the attack using options.Cron().
func (s *Server) ExecuteAttack(attackType AttackType, options core.AttackConfig, launchMode string) (uid string, err error) {
	uid = options.GetUID()
	if len(uid) == 0 {
		uid = uuid.New().String()
	}

	exp := &core.Experiment{
		Uid:            uid,
		Status:         core.Created,
		Kind:           options.AttackKind(),
		Action:         options.String(),
		RecoverCommand: options.RecoverData(),
		LaunchMode:     launchMode,
	}
	if err = s.expStore.Set(context.Background(), exp); err != nil {
		err = perr.WithStack(err)
		return
	}

	defer func() {
		if err != nil {
			if err := s.expStore.Update(context.Background(), uid, core.Error, err.Error(), options.RecoverData()); err != nil {
				log.Error("failed to update experiment", zap.Error(err))
			}
			return
		}

		var newStatus string
		if len(options.Cron()) > 0 {
			newStatus = core.Scheduled
		} else {
			newStatus = core.Success
		}
		if err := s.expStore.Update(context.Background(), uid, newStatus, "", options.RecoverData()); err != nil {
			log.Error("failed to update experiment", zap.Error(err))
		}
	}()

	env := s.newEnvironment(uid)
	if len(options.Cron()) > 0 {
		if err = s.Cron.ScheduleRuns(exp, options.Cron(), scheduledRunFuncs(attackType, exp, env)); err != nil {
			err = perr.WithStack(err)
			return
		}
	} else {
		if err = attackType.Attack(options, env); err != nil {
			err = perr.WithStack(err)
			return
		}
	}
	return
}

func scheduledRunFuncs(attackType AttackType, exp *core.Experiment, env Environment) func(*core.ExperimentRun, func(string) error) (scheduler.RunFuncs, error) {
	template := exp.RecoverCommand
	return func(run *core.ExperimentRun, publish func(string) error) (scheduler.RunFuncs, error) {
		options, err := core.DecodeAttackConfig(exp.Kind, template)
		if err != nil {
			return scheduler.RunFuncs{}, err
		}
		var once sync.Once
		publishRecovery := func() {
			once.Do(func() {
				_ = publish(options.RecoverData())
			})
		}
		return scheduler.RunFuncs{
			Attack: func() error {
				var err error
				if attack, ok := attackType.(earlyRecoveryAttack); ok {
					err = attack.attackWithRecovery(options, env, publishRecovery)
				} else {
					err = attackType.Attack(options, env)
				}
				if err == nil {
					publishRecovery()
				} else if cmd, ok := options.(*core.NetworkCommand); ok && cmd.RollbackFailed {
					// A failed run has no recovery timer. Stop subsequent runs and
					// retain the experiment UID for an explicit recovery attempt.
					return errors.Join(err, env.Chaos.Cron.Remove(exp.ID),
						env.Chaos.expStore.Update(context.Background(), exp.Uid, core.Error, err.Error(), cmd.RecoverData()))
				}
				return err
			},
			Recover: func() error {
				return attackType.Recover(core.Experiment{
					ID: exp.ID, Uid: exp.Uid, CreatedAt: exp.CreatedAt, UpdatedAt: exp.UpdatedAt,
					Status: exp.Status, Message: exp.Message, Kind: exp.Kind, Action: exp.Action,
					RecoverCommand: run.RecoverCommand, LaunchMode: exp.LaunchMode,
				}, env)
			},
		}, nil
	}
}
