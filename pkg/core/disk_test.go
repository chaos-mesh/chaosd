// Copyright 2023 Chaos Mesh Authors.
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
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func Test_initSize(t *testing.T) {
	opt := DiskOption{
		Action: DiskFillAction,
		Size:   "1024M",
	}
	byteSize, err := initSize(&opt)
	assert.NoError(t, err)
	assert.EqualValues(t, 1024<<20, byteSize)

	opt.Percent = "99%"
	opt.Size = ""
	byteSize, err = initSize(&opt)
	assert.NoError(t, err)
	t.Logf("percent %s with bytesize %sGB\n", opt.Percent, strconv.Itoa(int(byteSize>>30)))

	opt.Percent = ""
	opt.Size = ""
	_, err = initSize(&opt)
	assert.Error(t, err)
}

func Test_initPath(t *testing.T) {
	opt := DiskOption{
		Action: DiskFillAction,
		Path:   "/1/12/1/2/1/21",
	}
	_, err := initPath(&opt)
	assert.Error(t, err)
}

func TestDiskAttackDurationValidation(t *testing.T) {
	for _, tc := range []struct {
		duration string
		invalid  bool
	}{
		{"", false},
		{"100ms", false},
		{"1m", false},
		{"10", true},
		{"invalid", true},
	} {
		t.Run(tc.duration, func(t *testing.T) {
			config := DiskAttackConfig{
				Action:   DiskWritePayloadAction,
				Duration: tc.duration}
			if err := config.Validate(); (err != nil) != tc.invalid {
				t.Errorf("duration=%q: %v", tc.duration, err)
			}
		})
	}
}

func TestDiskPreProcessDurationValidation(t *testing.T) {
	for _, entry := range []struct {
		name      string
		newOption func() *DiskOption
	}{
		{"cli", NewDiskOption},
		{"server", NewDiskOptionForServer},
	} {
		t.Run(entry.name, func(t *testing.T) {
			for _, tc := range []struct {
				duration string
				invalid  bool
			}{
				{"", false},
				{" ", false},
				{"100ms", false},
				{"0", true},
				{"-1s", true},
				{"1m", false},
				{"10", true},
				{"invalid", true},
			} {
				t.Run(tc.duration, func(t *testing.T) {
					dir := t.TempDir()
					opt := entry.newOption()
					opt.Action = DiskWritePayloadAction
					opt.Duration = tc.duration
					opt.Path = dir
					opt.Size = "1M"
					config, err := opt.PreProcess()
					if tc.invalid {
						assert.Error(t, err)
						assert.Nil(t, config)
						assert.Equal(t, dir, opt.Path, "invalid duration must be rejected before preparing a file path")
					} else if assert.NoError(t, err) && assert.NotNil(t, config) {
						assert.Equal(t, strings.TrimSpace(tc.duration), config.Duration)
					}
					entries, err := os.ReadDir(dir)
					assert.NoError(t, err)
					assert.Empty(t, entries)
				})
			}
		})
	}
}

func TestDiskSizeInputs(t *testing.T) {
	for _, newOption := range []func() *DiskOption{NewDiskOption, NewDiskOptionForServer} {
		opt := newOption()
		opt.Action = DiskFillAction
		dir := t.TempDir()
		opt.Path, opt.Size = dir, "-1MiB"
		_, err := opt.PreProcess()
		assert.Error(t, err)
		opt.Size = ""
		for _, percent := range []string{"0%", "-1%", "101%", "50%%", "50 %"} {
			opt.Path, opt.Percent = dir, percent
			_, err := opt.PreProcess()
			assert.Error(t, err, percent)
		}
		opt.Duration = " 5s "
		for _, percent := range []string{"50", "50%", " 50 ", " 50% "} {
			opt.Path, opt.Percent = dir, percent
			cfg, err := opt.PreProcess()
			if assert.NoError(t, err, percent) {
				assert.Equal(t, opt.Kind, cfg.Kind)
				assert.NotNil(t, cfg.FAllocateOption)
				assert.Equal(t, "5s", cfg.Duration)
			}
		}
	}
}
