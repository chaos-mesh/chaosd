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
	"math/big"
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
	if strings.TrimSpace(r.Addr) == "" {
		return errors.New("addr of redis server is required")
	}
	switch r.Action {
	case RedisSentinelRestartAction, RedisSentinelStopAction:
		if err := validateConfigFile(r.Conf, "conf", os.O_RDWR); err != nil {
			return err
		}
		// Sentinel rewrites the configured path, even after a restart without FLUSHCONFIG.
		return validateConfigDirectory(r.Conf, "Sentinel")
	case RedisCachePenetrationAction:
		if r.RequestNum <= 0 {
			return errors.New("request-num must be positive")
		}
	case RedisCacheLimitAction:
		if strings.TrimSpace(r.CacheSize) == "" && r.Percent == "" {
			return errors.New("cacheSize or percent is required")
		}
		if r.CacheSize != "" && r.CacheSize != "0" && r.Percent != "" {
			return errors.New("only one of cachesize and percent can be set")
		}
		if r.Percent != "" {
			_, err := r.cachePercentage()
			return err
		}
	case RedisCacheExpirationAction:
		if expiration, err := time.ParseDuration(r.Expiration); err != nil || expiration < 0 {
			return errors.New("expiration must be a non-negative duration")
		}
		if r.Option != "" && !ValidOptions[r.Option] {
			return errors.New("option invalid")
		}
	default:
		return errors.Errorf("unsupported Redis action %s", r.Action)
	}
	return nil
}

// Redis scales the current limit, so a percentage above 100 can raise it.
func (r *RedisCommand) cachePercentage() (*big.Rat, error) {
	number, ok := strings.CutSuffix(r.Percent, "%")
	// Keep the original numeric syntax. Rat alone also accepts fractions like "1/2".
	if n, err := strconv.ParseFloat(number, 64); !ok || err != nil || n <= 0 {
		return nil, errors.New("expected a positive percentage such as 50% or 125%")
	}
	percent, ok := new(big.Rat).SetString(number)
	if !ok {
		return nil, errors.New("expected a finite percentage")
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
	current, err := strconv.ParseInt(r.OriginCacheSize, 10, 64)
	if err != nil {
		return "", err
	}
	// Keep the exact ratio until the final division into whole bytes.
	size := percent.Mul(percent, big.NewRat(current, 100))
	bytes := new(big.Int).Quo(size.Num(), size.Denom())
	if !bytes.IsInt64() {
		return "", errors.New("Redis cache limit exceeds the supported byte range")
	}
	return bytes.String(), nil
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
