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

package chaosd

import (
	"context"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type redisExpirationHook struct {
	args []any
}

func (*redisExpirationHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (*redisExpirationHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *redisExpirationHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		h.args = cmd.Args()
		cmd.(*redis.BoolCmd).SetVal(true)
		return nil
	}
}

func TestRedisExpirationCommand(t *testing.T) {
	cli := redis.NewClient(&redis.Options{Addr: "unused"})
	defer cli.Close()
	hook := &redisExpirationHook{}
	cli.AddHook(hook)

	for _, tc := range []struct {
		expiration, option string
		want               []any
	}{
		{"0", "", []any{"expire", "key", int64(0)}},
		{"2s", "XX", []any{"expire", "key", int64(2), "XX"}},
		{"500ms", "", []any{"pexpire", "key", int64(500)}},
		{"1.5s", "NX", []any{"pexpire", "key", int64(1500), "NX"}},
		{"1ns", "GT", []any{"pexpire", "key", int64(1), "GT"}},
		{"1.0015s", "LT", []any{"pexpire", "key", int64(1002), "LT"}},
		{"9223372036854775807ns", "XX", []any{"pexpire", "key", int64(9223372036855), "XX"}},
	} {
		t.Run(tc.expiration, func(t *testing.T) {
			attack := &core.RedisCommand{Key: "key", Expiration: tc.expiration, Option: tc.option}
			require.NoError(t, (&Server{}).expireKeys(attack, cli))
			require.Equal(t, tc.want, hook.args)
		})
	}
}
