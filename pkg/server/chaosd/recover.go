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

package chaosd

import (
	"context"

	perr "github.com/pkg/errors"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

// RecoverAttack recovers an experiment or cancels its schedule.
// Scheduled experiments must be canceled in the service that owns their cron entry.
// An active scheduled run keeps its existing recovery timer.
func (s *Server) RecoverAttack(uid string) error {
	exp, err := s.expStore.FindByUid(context.Background(), uid)
	if err != nil {
		return err
	}

	if exp == nil {
		return perr.Errorf("experiment %s not found", uid)
	}

	if exp.UsesNetworkRules() || canRetryNetworkRollback(exp) {
		return s.recoverNetworkRules(exp, "")
	}

	if exp.Kind == core.NetworkAttack && exp.Action == core.NetworkDNSAction && exp.NetworkPending {
		if err := NetworkAttack.Recover(*exp, s.newEnvironment(uid)); err != nil {
			return err
		}
		exp.Status, exp.Message, exp.NetworkPending = core.Destroyed, "", false
		return s.expStore.SaveNetwork(context.Background(), exp, nil)
	}

	if exp.Status == core.Destroyed {
		return nil
	}

	if exp.Status != core.Success && exp.Status != core.Scheduled {
		return perr.Errorf("can not recover %s experiment", exp.Status)
	}

	attemptRecovery := true
	if exp.Status == core.Scheduled {
		if err = s.Cron.Remove(exp.ID); err != nil {
			return perr.WithMessage(err, "failed to remove scheduled task")
		}
		attemptRecovery = false
	}

	if attemptRecovery {
		var attackType AttackType
		switch exp.Kind {
		case core.ProcessAttack:
			attackType = ProcessAttack
		case core.NetworkAttack:
			attackType = NetworkAttack
		case core.HostAttack:
			attackType = HostAttack
		case core.StressAttack:
			attackType = StressAttack
		case core.DiskAttack:
			attackType = DiskAttack
		case core.DiskServerAttack:
			attackType = DiskServerAttack
		case core.JVMAttack:
			attackType = JVMAttack
		case core.ClockAttack:
			attackType = ClockAttack
		case core.KafkaAttack:
			attackType = KafkaAttack
		case core.RedisAttack:
			attackType = RedisAttack
		case core.FileAttack:
			attackType = FileAttack
		case core.HTTPAttack:
			attackType = HTTPAttack
		case core.VMAttack:
			attackType = VMAttack
		case core.UserDefinedAttack:
			attackType = UserDefinedAttack
		default:
			return perr.Errorf("chaos experiment kind %s not found", exp.Kind)
		}

		env := s.newEnvironment(uid)
		if err = attackType.Recover(*exp, env); err != nil {
			return perr.WithMessagef(err, "Recover experiment %s failed", uid)
		}
	}

	if err := s.expStore.UpdateByID(context.Background(), exp.ID, core.Destroyed, "", exp.RecoverCommand); err != nil {
		return perr.WithStack(err)
	}
	return nil
}

func canRetryNetworkRollback(exp *core.Experiment) bool {
	if exp.Status != core.Error || exp.Kind != core.NetworkAttack {
		return false
	}
	options, err := exp.GetRequestCommand()
	if err != nil {
		return false
	}
	cmd := options.(*core.NetworkCommand)
	return cmd.RollbackFailed && (cmd.NeedApplyTC() || cmd.Action == core.NetworkPartitionAction)
}
