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

package chaosd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"syscall"

	"github.com/chaos-mesh/chaos-mesh/pkg/bpm"
	"github.com/go-logr/zapr"
	"github.com/pingcap/log"
	"github.com/shirou/gopsutil/v4/process"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type stressAttack struct{}

var StressAttack AttackType = stressAttack{}

const (
	CPUSTRESSORTOOL    = "stress-ng"
	MEMORYSTRESSORTOOL = "memStress"
)

func stressCommandArgs(attack *core.StressCommand) (string, []string, error) {
	var tool string
	var args []string
	switch attack.Action {
	case core.StressCPUAction:
		tool = CPUSTRESSORTOOL
		args = []string{
			"--cpu-load-slice", "10", "--cpu-method", "sqrt",
			"--cpu", strconv.Itoa(attack.Workers), "--cpu-load", strconv.Itoa(attack.Load),
		}
	case core.StressMemAction:
		tool = MEMORYSTRESSORTOOL
		args = []string{"--workers", strconv.Itoa(attack.Workers)}
		if attack.Size != "" {
			args = append(args, "--size")
			args = append(args, strings.Fields(attack.Size)...)
		}
	default:
		return "", nil, errors.New("stressors: Invalid value: {}: missing stressors")
	}
	if attack.Workers == 0 {
		return tool, nil, nil
	}
	for _, option := range attack.Options {
		args = append(args, strings.Fields(option)...)
	}
	return tool, args, nil
}

func (stressAttack) Attack(options core.AttackConfig, _ Environment) (err error) {
	attack := options.(*core.StressCommand)
	stressorTool, args, err := stressCommandArgs(attack)
	if err != nil {
		return err
	}

	log.Info("stressors normalize", zap.String("arguments", strings.Join(args, " ")))

	cmd := bpm.DefaultProcessBuilder(stressorTool, args...).
		Build(context.Background())

	// Build will set SysProcAttr.Pdeathsig = syscall.SIGTERM, and so stress-ng will exit while chaosd exit
	// so reset it here
	cmd.SysProcAttr = &syscall.SysProcAttr{}

	zapLogger, err := zap.NewDevelopment()
	if err != nil {
		return err
	}
	logger := zapr.NewLogger(zapLogger)
	backgroundProcessManager := bpm.StartBackgroundProcessManager(nil, logger)
	_, err = backgroundProcessManager.StartProcess(context.Background(), cmd)
	if err != nil {
		return
	}

	attack.StressngPid = int32(cmd.Process.Pid)
	log.Info(fmt.Sprintf("Start %s process successfully", stressorTool), zap.String("command", cmd.String()), zap.Int32("Pid", attack.StressngPid))

	return nil
}

func (stressAttack) Recover(exp core.Experiment, _ Environment) error {
	config, err := exp.GetRequestCommand()
	if err != nil {
		return err
	}
	attack := config.(*core.StressCommand)
	proc, err := process.NewProcess(attack.StressngPid)
	if err != nil {
		log.Warn("Failed to get process", zap.Error(err))
		if errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return err
	}

	procName, err := proc.Name()
	if err != nil {
		return err
	}

	if !strings.Contains(procName, CPUSTRESSORTOOL) && !strings.Contains(procName, MEMORYSTRESSORTOOL) {
		log.Warn("the process is not stress-ng or memStress, maybe it is killed by manual")
		return nil
	}

	if err := proc.Kill(); err != nil {
		log.Error("the process kill failed", zap.Error(err))
		return err
	}

	return nil
}
