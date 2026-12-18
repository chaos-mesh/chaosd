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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pingcap/errors"
	"golang.org/x/sys/unix"
)

type AttackConfig interface {
	Validate() error
	Cron() string
	ScheduleDuration() (*time.Duration, error)
	// String is replacement of .Action
	String() string
	// RecoverData is replacement of earlier .String()
	RecoverData() string

	// AttackKind returns the kind of attack
	AttackKind() string

	// CompleteDefaults is used to fill flags with default values
	CompleteDefaults()

	// GetUID returns the experiment's ID
	GetUID() string
}

type SchedulerConfig struct {
	Schedule string `json:"schedule"`
	// Positive Go duration for scheduled attacks, e.g. "1m30s". Optional for HTTP request.
	Duration string `json:"duration"`
}

func (config SchedulerConfig) Cron() string {
	return config.Schedule
}

func (config SchedulerConfig) ScheduleDuration() (*time.Duration, error) {
	if len(config.Duration) == 0 {
		return nil, nil
	}
	duration, err := time.ParseDuration(config.Duration)
	return &duration, err
}

type CommonAttackConfig struct {
	SchedulerConfig

	Action string `json:"action"`
	Kind   string `json:"kind"`
	UID    string `json:"uid"`
}

func (config CommonAttackConfig) String() string {
	return config.Action
}

func (config CommonAttackConfig) AttackKind() string {
	return config.Kind
}

// CompleteDefaults no-op implementation
func (config *CommonAttackConfig) CompleteDefaults() {}

// Validate does a basic validation of common parameters
func (config *CommonAttackConfig) Validate() error {
	if config.Schedule != "" {
		return config.validatePositiveDuration()
	}
	return nil
}

func (config SchedulerConfig) validatePositiveDuration() error {
	d, err := config.ScheduleDuration()
	if err != nil || d == nil || *d <= 0 {
		return errors.New("duration must be positive, e.g. 500ms or 1m30s")
	}
	return nil
}

// ValidateExperimentUID checks an explicitly supplied UID on creation only.
func ValidateExperimentUID(uid string) error {
	if err := uuid.Validate(uid); err != nil {
		return ErrAttackConfigValidation.New("uid must be a valid UUID")
	}
	return nil
}

func (config *CommonAttackConfig) GetUID() string {
	return config.UID
}

// ParsePercentage parses a positive percentage with a required percent sign.
func ParsePercentage(value string) (float64, error) {
	number, ok := strings.CutSuffix(value, "%")
	percent, err := strconv.ParseFloat(number, 64)
	if !ok || err != nil || !(percent > 0 && percent <= 100) {
		return 0, errors.New("expected a percentage greater than 0% and at most 100%")
	}
	return percent, nil
}

func validateConfigFile(path, field string, access int) error {
	if strings.TrimSpace(path) == "" {
		return errors.Errorf("%s is required", field)
	}
	info, err := os.Stat(path)
	if err != nil {
		return errors.Wrap(err, field)
	}
	if !info.Mode().IsRegular() {
		return errors.Errorf("%s must be a regular file", field)
	}
	file, err := os.OpenFile(path, access, 0)
	if err != nil {
		return errors.Wrap(err, field)
	}
	return file.Close()
}

// Replacing a configuration through a sibling file requires write and search access.
func validateConfigDirectory(path, service string) error {
	dir := filepath.Dir(path)
	if err := unix.Access(dir, unix.W_OK|unix.X_OK); err != nil {
		return errors.Wrapf(err, "cannot write to %s configuration directory %q", service, dir)
	}
	return nil
}
