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
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pingcap/errors"
)

const (
	RedisSentinelRestartAction  = "restart"
	RedisSentinelStopAction     = "stop"
	RedisCachePenetrationAction = "penetration"
	RedisCacheLimitAction       = "cacheLimit"
	RedisCacheExpirationAction  = "expiration"
)

var (
	_            AttackConfig = &RedisCommand{}
	ValidOptions              = map[string]bool{"XX": true, "NX": true, "GT": true, "LT": true}
)

type RedisCommand struct {
	CommonAttackConfig

	Addr        string `json:"addr,omitempty"`
	Password    string `json:"password,omitempty"`
	Conf        string `json:"conf,omitempty"`
	FlushConfig bool   `json:"flushConfig,omitempty"`
	RedisPath   string `json:"redisPath,omitempty"`
	RequestNum  int    `json:"requestNum,omitempty"`
	CacheSize   string `json:"cacheSize,omitempty"`
	Percent     string `json:"percent,omitempty"`
	Key         string `json:"key,omitempty"`
	Expiration  string `json:"expiration,omitempty"`
	Option      string `json:"option,omitempty"`

	OriginCacheSize string `json:"originCacheSize,omitempty"`
}

func (r *RedisCommand) Validate() error {
	if err := r.CommonAttackConfig.Validate(); err != nil {
		return err
	}
	// go-redis treats absolute paths as Unix sockets.
	if !strings.HasPrefix(r.Addr, "/") {
		r.Addr = strings.TrimSpace(r.Addr)
	}
	if r.Addr == "" {
		return errors.New("addr of redis server is required")
	}
	switch r.Action {
	case RedisSentinelRestartAction, RedisSentinelStopAction:
		return validateConfigFile(r.Conf, "conf", os.O_RDWR)
	case RedisCachePenetrationAction:
		if r.RequestNum <= 0 {
			return errors.New("request-num must be positive")
		}
	case RedisCacheLimitAction:
		if r.Percent != "" {
			if r.CacheSize != "" {
				return errors.New("only one of cacheSize and percent can be set")
			}
			r.Percent = strings.TrimSpace(r.Percent)
			_, err := r.cachePercentage()
			return err
		}
		if r.CacheSize == "" {
			return errors.New("cacheSize or percent is required")
		}
		r.CacheSize = strings.TrimSpace(r.CacheSize)
		return validateRedisCacheSize(r.CacheSize)
	case RedisCacheExpirationAction:
		r.Expiration = strings.TrimSpace(r.Expiration)
		if expiration, err := time.ParseDuration(r.Expiration); err != nil || expiration < 0 {
			return errors.New("expiration must be a non-negative duration")
		}
		option := strings.TrimSpace(r.Option)
		if r.Option != "" && !ValidOptions[option] {
			return errors.New("option invalid")
		}
		r.Option = option
	default:
		return errors.Errorf("unsupported Redis action %s", r.Action)
	}
	return nil
}

// Redis uses decimal multiples for k/m/g and binary multiples for kb/mb/gb.
var redisSizeUnits = map[string]uint64{
	"": 1, "b": 1,
	"k": 1_000, "m": 1_000_000, "g": 1_000_000_000,
	"kb": 1 << 10, "mb": 1 << 20, "gb": 1 << 30,
}

func validateRedisCacheSize(size string) error {
	if size == "0" {
		return nil
	}
	suffix := strings.TrimLeft(size, "0123456789")
	digits := strings.TrimSuffix(size, suffix)
	unit, ok := redisSizeUnits[strings.ToLower(suffix)]
	n, err := strconv.ParseUint(digits, 10, 64)
	// Redis memtoull accepts up to 127 digits and units of at most two ASCII bytes.
	if len(digits) > 127 || len(suffix) > 2 || !ok || err != nil || n == 0 || n > math.MaxUint64/unit {
		return errors.New("cacheSize must be a positive Redis size such as 100mb, or 0 to remove the limit")
	}
	return nil
}

// Redis scales the current limit, so a percentage above 100 can raise it.
func (r *RedisCommand) cachePercentage() (float64, error) {
	number, ok := strings.CutSuffix(r.Percent, "%")
	percent, err := strconv.ParseFloat(number, 64)
	if !ok || err != nil || !(percent > 0) || math.IsInf(percent, 0) {
		return 0, errors.New("expected a positive percentage such as 50% or 125%")
	}
	return percent, nil
}

// CacheLimit returns the maxmemory value to apply without changing the recovery data.
func (r *RedisCommand) CacheLimit() (string, error) {
	if r.Percent == "" {
		return r.CacheSize, nil
	}
	percent, err := r.cachePercentage()
	if err != nil {
		return "", err
	}
	current, err := strconv.ParseUint(r.OriginCacheSize, 10, 64)
	if err != nil {
		return "", err
	}
	size := math.Floor(float64(current) * percent / 100)
	if size < 1 {
		return "", ErrAttackConfigValidation.New("percentage must yield at least one byte, use an explicit size of 0 to remove the limit")
	}
	if size >= 1<<63 {
		return "", ErrAttackConfigValidation.New("Redis cache limit exceeds the supported byte range")
	}
	return strconv.FormatInt(int64(size), 10), nil
}

func (r RedisCommand) RecoverData() string {
	data, _ := json.Marshal(r)

	return string(data)
}

func NewRedisCommand() *RedisCommand {
	return &RedisCommand{
		Kind: RedisAttack,
	}
}
