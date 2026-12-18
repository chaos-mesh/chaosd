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

package core

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/pingcap/log"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaos-mesh/pkg/time/utils"
)

const (
	ClockAction = "clock"
)

type ClockOption struct {
	CommonAttackConfig

	Pid int `json:"pid,omitempty"`

	TimeOffset string `json:"time-offset,omitempty"`
	SecDelta   int64
	NsecDelta  int64

	//revive:disable-next-line:var-naming Preserve the public clock configuration field.
	ClockIdsSlice string `json:"clock-ids-slice,omitempty"`

	Store ClockFuncStore

	//revive:disable-next-line:var-naming Preserve the public field and persisted recovery JSON key.
	ClockIdsMask uint64
}

type ClockFuncStore struct {
	CodeOfGetClockFunc []byte
	OriginAddress      uint64
}

func NewClockOption() *ClockOption {
	return &ClockOption{
		Kind:          ClockAttack,
		ClockIdsSlice: "CLOCK_REALTIME",
	}
}

func (opt *ClockOption) PreProcess() error {
	if err := opt.Validate(); err != nil {
		return err
	}
	if opt.Pid <= 0 {
		return fmt.Errorf("pid must be positive")
	}
	if opt.ClockIdsSlice == "" {
		return fmt.Errorf("clock-ids-slice must not be empty")
	}
	clkIDs := strings.Split(opt.ClockIdsSlice, ",")

	offset, err := time.ParseDuration(opt.TimeOffset)
	if err != nil {
		return err
	}
	opt.SecDelta = int64(offset / time.Second)
	opt.NsecDelta = int64(offset % time.Second)

	clockIDsMask, err := utils.EncodeClkIds(clkIDs)
	if err != nil {
		log.Error("error while converting clock ids to mask", zap.Error(err))
		return err
	}
	if clockIDsMask == 0 {
		log.Error("clock ids must not be empty")
		return fmt.Errorf("clock ids must not be empty")
	}
	opt.ClockIdsMask = clockIDsMask

	if uint64(opt.SecDelta) > 1<<31 {
		log.Warn("Monotonic clock will be broken when sec delta is too large or too small.")
		if uint64(opt.SecDelta) > 1<<56 {
			log.Warn("Time zone info will be broken when sec delta is too large or too small.")
		}
	}

	if uint64(opt.NsecDelta) > 1<<56 {
		log.Warn("Time will be broken when nanosecond delta is too large or too small")
	}

	// Since os.FindProcess in unix systems will always succeed
	// regardless of whether the process exists (https://pkg.go.dev/os#FindProcess),
	// we need to use process.Signal to check if pid is accessible.
	process, err := os.FindProcess(opt.Pid)
	if err != nil {
		log.Error("failed to find process", zap.Error(err))
		return err
	}

	err = process.Signal(syscall.Signal(0))
	if err != nil {
		log.Error("pid may not be accessible", zap.Error(err))
		return err
	}
	return nil
}

func (opt ClockOption) RecoverData() string {
	data, _ := json.Marshal(opt)

	return string(data)
}
