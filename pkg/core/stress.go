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

package core

import (
	"encoding/json"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/dustin/go-humanize"
	"github.com/pingcap/errors"
)

const (
	StressCPUAction      = "cpu"
	StressMemAction      = "mem"
	DefaultMemoryWorkers = 1
	DefaultMemoryTime    = "0s"
)

type StressCommand struct {
	CommonAttackConfig

	Load    int `json:"load,omitempty"`
	Workers int `json:"workers,omitempty"`
	// Fixed total memory across all workers, e.g. 100MiB. Bare numbers are bytes.
	Size string `json:"size,omitempty"`
	// Time to reach the target memory size, e.g. 5s. Defaults to 0s (immediate).
	Time string `json:"time,omitempty"`
	// Additional stress-ng arguments for CPU stress only.
	Options     []string `json:"options,omitempty"`
	StressngPid int32    `json:"stress-ng-pid,omitempty"`
}

var _ AttackConfig = &StressCommand{}

func (s *StressCommand) Validate() error {
	if err := s.CommonAttackConfig.Validate(); err != nil {
		return err
	}
	if len(s.Action) == 0 {
		return errors.New("action not provided")
	}
	switch s.Action {
	case StressCPUAction:
		if s.Load < 1 || s.Load > 100 {
			return errors.New("CPU load must be between 1 and 100")
		}
		if s.Workers == 0 {
			return errors.New("CPU workers must be nonzero")
		}
	case StressMemAction:
		if len(s.Options) > 0 {
			return errors.New("memory stress no longer accepts options. Use size, workers and time directly")
		}
		if s.Workers <= 0 {
			return errors.New("memory workers must be positive")
		}
		s.Size = strings.TrimSpace(s.Size)
		s.Time = strings.TrimSpace(s.Time)
		if strings.IndexFunc(s.Size, unicode.IsSpace) >= 0 {
			return errors.New("memory size must not contain whitespace, e.g. use 100MiB")
		}
		size, err := humanize.ParseBytes(s.Size)
		perWorker := size / uint64(s.Workers)
		if err != nil || perWorker == 0 || perWorker > math.MaxInt {
			return errors.New("memory size must specify a positive byte count per worker, e.g. 100MiB")
		}
		if ramp, err := time.ParseDuration(s.Time); err != nil || ramp < 0 {
			return errors.New("memory time must be a non-negative duration, e.g. 0s or 5s")
		}
	default:
		return errors.Errorf("unsupported stress action %s", s.Action)
	}

	return nil
}

func (s StressCommand) RecoverData() string {
	data, _ := json.Marshal(s)

	return string(data)
}

func NewStressCommand() *StressCommand {
	return &StressCommand{
		Kind: StressAttack,
	}
}
