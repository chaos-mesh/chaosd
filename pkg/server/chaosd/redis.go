// Copyright 2022 Chaos Mesh Authors.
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
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"time"

	"github.com/pingcap/errors"
	"github.com/redis/go-redis/v9"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type redisAttack struct{}

var RedisAttack AttackType = redisAttack{}

const (
	STATUSOK = "OK"
	OPTIONNX = "NX"
	OPTIONXX = "XX"
	OPTIONGT = "GT"
	OPTIONLT = "LT"
)

func (redisAttack) Attack(options core.AttackConfig, env Environment) error {
	attack := options.(*core.RedisCommand)

	cli := redis.NewClient(&redis.Options{
		Addr:     attack.Addr,
		Password: attack.Password,
	})
	defer cli.Close()
	_, err := cli.Ping(context.Background()).Result()
	if err != nil {
		return errors.WithStack(err)
	}

	switch attack.Action {
	case core.RedisSentinelRestartAction:
		err := env.Chaos.shutdownSentinelServer(attack, cli)
		if err != nil {
			return errors.WithStack(err)
		}
		return env.Chaos.recoverSentinelStop(attack)

	case core.RedisSentinelStopAction:
		return env.Chaos.shutdownSentinelServer(attack, cli)

	case core.RedisCachePenetrationAction:
		pipe := cli.Pipeline()
		for i := 0; i < attack.RequestNum; i++ {
			pipe.Get(context.Background(), "CHAOS_MESH_nqE3BWm7khHv")
		}
		_, err := pipe.Exec(context.Background())
		if err != redis.Nil {
			return errors.WithStack(err)
		}

	case core.RedisCacheLimitAction:
		maxmemory, err := cli.ConfigGet(context.Background(), "maxmemory").Result()
		if err != nil {
			return errors.WithStack(err)
		}
		attack.OriginCacheSize = maxmemory["maxmemory"]

		var cacheSize string
		if attack.Percent != "" {
			percentage, err := core.ParsePercentage(attack.Percent)
			if err != nil {
				return errors.WithStack(err)
			}
			originCacheSize, err := strconv.ParseFloat(attack.OriginCacheSize, 64)
			if err != nil {
				return errors.WithStack(err)
			}
			cacheSize = fmt.Sprint(int(math.Floor(originCacheSize / 100.0 * percentage)))
		} else {
			cacheSize = attack.CacheSize
		}

		result, err := cli.ConfigSet(context.Background(), "maxmemory", cacheSize).Result()
		if err != nil {
			return errors.WithStack(err)
		}
		if result != STATUSOK {
			return errors.WithStack(errors.Errorf("redis command status is %s", result))
		}

	case core.RedisCacheExpirationAction:
		return env.Chaos.expireKeys(attack, cli)
	}
	return nil
}

func (redisAttack) Recover(exp core.Experiment, env Environment) error {
	config, err := exp.GetRequestCommand()
	if err != nil {
		return err
	}
	attack := config.(*core.RedisCommand)

	switch attack.Action {
	case core.RedisSentinelStopAction:
		return env.Chaos.recoverSentinelStop(attack)

	case core.RedisCacheLimitAction:
		cli := redis.NewClient(&redis.Options{
			Addr:     attack.Addr,
			Password: attack.Password,
		})

		defer cli.Close()
		result, err := cli.ConfigSet(context.Background(), "maxmemory", attack.OriginCacheSize).Result()
		if err != nil {
			return errors.WithStack(err)
		}
		if result != STATUSOK {
			return errors.WithStack(errors.Errorf("redis command status is %s", result))
		}
	}
	return nil
}

func (s *Server) shutdownSentinelServer(attack *core.RedisCommand, cli *redis.Client) error {
	// A scheduled run can start long after its configuration was validated.
	if attack.Cron() != "" {
		if err := attack.Validate(); err != nil {
			return err
		}
	}
	if attack.FlushConfig {
		// Because redis.Client doesn't have the func `FlushConfig()`, a redis.SentinelClient has to be created
		sentinelCli := redis.NewSentinelClient(&redis.Options{
			Addr: attack.Addr,
		})
		defer sentinelCli.Close()
		result, err := sentinelCli.FlushConfig(context.Background()).Result()
		if err != nil {
			return errors.WithStack(err)
		}
		if result != STATUSOK {
			return errors.WithStack(errors.Errorf("redis command status is %s", result))
		}
	}

	// If cli.Shutdown() runs successfully, the result will be nil and the err will be "connection refused"
	result, err := cli.Shutdown(context.Background()).Result()
	if result != "" {
		return errors.WithStack(err)
	}

	return nil
}

func (s *Server) recoverSentinelStop(attack *core.RedisCommand) error {
	if attack.Conf == "" {
		return errors.WithStack(errors.Errorf("redis config does not exist"))
	}
	var redisPath string
	if attack.RedisPath != "" {
		redisPath = attack.RedisPath + "/redis-server"
	} else {
		redisPath = "redis-server"
	}
	recoverCmd := exec.Command(redisPath, attack.Conf, "--sentinel")
	_, err := recoverCmd.CombinedOutput()
	if err != nil {
		return errors.WithStack(err)
	}
	return nil
}

func (s *Server) expireKeys(attack *core.RedisCommand, cli *redis.Client) error {

	expiration, err := time.ParseDuration(attack.Expiration)
	if err != nil {
		return errors.WithStack(err)
	}
	if attack.Key == "" {
		// Get all keys from the server
		allKeys, err := cli.Keys(context.Background(), "*").Result()
		if err != nil {
			return errors.WithStack(err)
		}

		for _, key := range allKeys {
			result, err := ExpireFunc(cli, key, expiration, attack.Option).Result()
			if err != nil {
				return errors.WithStack(err)
			}
			if !result {
				return errors.WithStack(errors.Errorf("expire failed"))
			}
		}
	} else {
		result, err := ExpireFunc(cli, attack.Key, expiration, attack.Option).Result()
		if err != nil {
			return errors.WithStack(err)
		}
		if !result {
			return errors.WithStack(errors.Errorf("expire failed"))
		}
	}

	return nil
}

func ExpireFunc(cli *redis.Client, key string, expiration time.Duration, option string) *redis.BoolCmd {
	// go-redis only exposes conditions on EXPIRE, which truncates to whole
	// seconds. Build PEXPIRE with the same conditions for fractional seconds.
	name, ttl := "expire", int64(expiration/time.Second)
	if expiration%time.Second != 0 {
		name, ttl = "pexpire", expiration.Milliseconds()
		// Round up after division so even 1ns stays positive without overflowing.
		if expiration%time.Millisecond > 0 {
			ttl++
		}
	}
	args := []any{name, key, ttl}
	switch option {
	case OPTIONNX, OPTIONXX, OPTIONGT, OPTIONLT:
		args = append(args, option)
	}
	ctx := context.Background()
	cmd := redis.NewBoolCmd(ctx, args...)
	_ = cli.Process(ctx, cmd) // Process records any error on cmd for Result.
	return cmd
}
