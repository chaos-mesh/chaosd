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
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScheduleConfig_ParseDuration(t *testing.T) {
	t.Run("EmptyDurationConfig", func(t *testing.T) {
		cfg := SchedulerConfig{}
		dur, err := cfg.ScheduleDuration()
		if dur != nil || err != nil {
			t.Errorf("invalid result. duration: %v, error: %v", dur, err)
		}
	})
	t.Run("CorrectDurationConfig", func(t *testing.T) {
		cfg := SchedulerConfig{
			Duration: "15m",
		}
		dur, err := cfg.ScheduleDuration()
		if dur == nil || err != nil {
			t.Errorf("invalid result. duration: %v, error: %v", dur, err)
		}
	})
	t.Run("WrongDurationConfig", func(t *testing.T) {
		cfg := SchedulerConfig{
			Duration: "m15",
		}
		dur, err := cfg.ScheduleDuration()
		if err == nil {
			t.Errorf("invalid result. duration: %v, error: %v", dur, err)
		}
	})
}

func TestAttackDurationValidation(t *testing.T) {
	for _, tc := range []struct {
		duration, schedule string
		invalid            bool
	}{
		{"", "", false},
		{"100ms", "", false},
		{"invalid", "", false},
		{"", "* * * * *", true},
		{"100ms", "* * * * *", false},
		{"0s", "* * * * *", true},
		{"-1s", "* * * * *", true},
		{"invalid", "* * * * *", true},
	} {
		config := CommonAttackConfig{Duration: tc.duration, Schedule: tc.schedule}
		if err := config.Validate(); (err != nil) != tc.invalid {
			t.Errorf("duration=%q schedule=%q: %v", tc.duration, tc.schedule, err)
		}
	}
}

func TestConfigFileAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(path, []byte("original"), 0600))
	sentinel := &RedisCommand{Action: RedisSentinelStopAction, Addr: "localhost:26379", Conf: path}
	kafka := &KafkaCommand{
		Action: KafkaFillAction, Topic: "orders", Host: "broker", Port: 9092,
		MessageSize: 128, MaxBytes: 4096, ReloadCommand: "reload", ConfigFile: path,
	}
	require.NoError(t, sentinel.Validate())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "original", string(data))

	if os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(path, 0400))
		require.NoError(t, kafka.Validate())
		require.ErrorIs(t, sentinel.Validate(), os.ErrPermission)

		t.Run("read-only configuration directory", func(t *testing.T) {
			dir := filepath.Dir(path)
			require.NoError(t, os.Chmod(path, 0600))
			t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0700)) })
			require.NoError(t, os.Chmod(dir, 0500))
			require.ErrorIs(t, sentinel.Validate(), os.ErrPermission)
			restart := *sentinel
			restart.Action = RedisSentinelRestartAction
			restart.FlushConfig = true
			require.ErrorIs(t, restart.Validate(), os.ErrPermission)

			require.ErrorIs(t, kafka.Validate(), os.ErrPermission)
			linked := *kafka
			linked.ConfigFile = filepath.Join(t.TempDir(), "config")
			require.NoError(t, os.Symlink(path, linked.ConfigFile))
			require.ErrorIs(t, linked.Validate(), os.ErrPermission)
			kafkaIO := &KafkaCommand{
				Action: KafkaIOAction, Topic: "orders", Host: "broker", Port: 9092,
				ConfigFile: path, NonReadable: true,
			}
			require.NoError(t, kafkaIO.Validate())
		})

		require.NoError(t, os.Chmod(path, 0200))
		require.ErrorIs(t, kafka.Validate(), os.ErrPermission)
		sentinel.Action = RedisSentinelRestartAction
		require.ErrorIs(t, sentinel.Validate(), os.ErrPermission)
	}
}
