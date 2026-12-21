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

package core

import (
	"strings"
	"testing"

	"github.com/joomcode/errorx"
)

func TestRedisExpirationOptions(t *testing.T) {
	for _, option := range []string{"", "NX", "XX", "GT", "LT", "invalid"} {
		t.Run(option, func(t *testing.T) {
			request := NewRedisCommand()
			request.Action = RedisCacheExpirationAction
			request.Addr = "127.0.0.1:6379"
			request.Expiration = "1m"
			request.Option = option
			err := request.Validate()
			if option == "invalid" {
				if err == nil {
					t.Fatal("invalid expiration option accepted")
				}
			} else if err != nil {
				t.Fatalf("valid expiration option rejected: %v", err)
			}
		})
	}
}

func TestRedisCacheLimitSelection(t *testing.T) {
	for _, size := range []string{"", "0", "1mb"} {
		t.Run(size, func(t *testing.T) {
			request := NewRedisCommand()
			request.Action = RedisCacheLimitAction
			request.Addr = "127.0.0.1:6379"
			request.Percent = "125%"
			request.CacheSize = size
			err := request.Validate()
			if size != "" {
				if err == nil {
					t.Fatal("both size and percentage accepted")
				}
			} else if err != nil {
				t.Fatalf("percentage without an explicit size rejected: %v", err)
			}
		})
	}
}

func TestRedisCacheLimit(t *testing.T) {
	for _, tc := range []struct{ current, percent, want string }{
		{"104857600", "125%", "131072000"},
		{"10000", "0.29%", "29"},
		{"1025", "50%", "512"},
	} {
		cmd := RedisCommand{OriginCacheSize: tc.current, Percent: tc.percent}
		if got, err := cmd.CacheLimit(); err != nil || got != tc.want {
			t.Errorf("%s of %s = %s, want %s, err = %v", tc.percent, tc.current, got, tc.want, err)
		}
	}
	for _, tc := range []struct{ current, percent string }{
		{"0", "50%"},
		{"1", "50%"},
		{"4611686018427387904", "200%"},
		{"9223372036854775807", "125%"},
	} {
		cmd := RedisCommand{OriginCacheSize: tc.current, Percent: tc.percent}
		if got, err := cmd.CacheLimit(); !errorx.IsOfType(err, ErrAttackConfigValidation) {
			t.Errorf("%s of %s: got %q, err = %v, want validation error", tc.percent, tc.current, got, err)
		}
	}
	cmd := RedisCommand{OriginCacheSize: "1024", CacheSize: "0"}
	if got, err := cmd.CacheLimit(); err != nil || got != "0" || cmd.OriginCacheSize != "1024" {
		t.Errorf("explicit zero: got %q, recovery size %q, err %v", got, cmd.OriginCacheSize, err)
	}
}

func TestRedisInputs(t *testing.T) {
	for _, cmd := range []RedisCommand{
		{Action: RedisCacheLimitAction},
		{Action: RedisCacheLimitAction, CacheSize: "-1"},
		{Action: RedisCacheLimitAction, CacheSize: "0mb"},
		{Action: RedisCacheLimitAction, CacheSize: "1.5mb"},
		{Action: RedisCacheLimitAction, CacheSize: "1MiB"},
		{Action: RedisCacheLimitAction, CacheSize: "1\u212a"}, // Kelvin sign, not an ASCII K
		{Action: RedisCacheLimitAction, CacheSize: strings.Repeat("0", 127) + "1"},
		{Action: RedisCacheLimitAction, CacheSize: "17179869184gb"},
		{Action: RedisCacheLimitAction, Percent: "50"},
		{Action: RedisCacheLimitAction, Percent: "1/2%"},
		{Action: RedisCacheLimitAction, Percent: "NaN%"},
		{Action: RedisCacheLimitAction, Percent: "+Inf%"},
		{Action: RedisCacheLimitAction, Percent: "-1%"},
		{Action: RedisCacheLimitAction, Percent: "0%"},
		{Action: RedisCachePenetrationAction, RequestNum: -1},
		{Action: RedisCacheExpirationAction, Expiration: "-1s"},
		{Action: RedisCacheExpirationAction, Expiration: "10"},
	} {
		cmd.Addr = "localhost:6379"
		if err := cmd.Validate(); err == nil {
			t.Errorf("accepted invalid input: %+v", cmd)
		}
	}
	for _, cmd := range []RedisCommand{
		{Action: RedisCacheLimitAction, CacheSize: "0"},
		{Action: RedisCacheLimitAction, CacheSize: "1024"},
		{Action: RedisCacheLimitAction, CacheSize: "10Mb"},
		{Action: RedisCacheExpirationAction, Expiration: "0"},
		{Action: RedisCachePenetrationAction, RequestNum: 1},
	} {
		cmd.Addr = "localhost:6379"
		if err := cmd.Validate(); err != nil {
			t.Errorf("%+v: %v", cmd, err)
		}
	}
}
