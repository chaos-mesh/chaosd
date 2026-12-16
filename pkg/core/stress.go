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
	"unicode"

	"github.com/dustin/go-humanize"
	"github.com/pingcap/errors"
)

const (
	StressCPUAction = "cpu"
	StressMemAction = "mem"
)

type StressCommand struct {
	CommonAttackConfig

	Load        int      `json:"load,omitempty"`
	Workers     int      `json:"workers,omitempty"`
	Size        string   `json:"size,omitempty"`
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
		if s.Workers <= 0 {
			return errors.New("memory workers must be positive")
		}
		// memStress receives size as a single argument and parses absolute sizes with go-humanize.
		if strings.IndexFunc(s.Size, unicode.IsSpace) >= 0 {
			return errors.New("memory size must be a single argument")
		}
		if strings.HasSuffix(s.Size, "%") {
			_, err := ParsePercentage(s.Size)
			return err
		}
		size, err := humanize.ParseBytes(s.Size)
		perWorker := size / uint64(s.Workers)
		if err != nil || perWorker == 0 || perWorker > math.MaxInt {
			return errors.New("memory size must specify a positive byte count per worker, e.g. 100MiB or 25%")
		}
	default:
		return errors.Errorf("unsupported stress action %s", s.Action)
	}

	return nil
}

func (s *StressCommand) CompleteDefaults() {
	if s.Action == StressMemAction {
		s.Size = strings.TrimSpace(s.Size)
		if s.Workers == 0 {
			s.Workers = 1
		}
	}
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
