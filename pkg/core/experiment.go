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

// Package core defines fault requests, validation, and persisted experiment models.
package core

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/go-logr/zapr"
	"github.com/pingcap/log"
	perr "github.com/pkg/errors"
)

const (
	Created   = "created"
	Success   = "success"
	Error     = "error"
	Scheduled = "scheduled"
	Destroyed = "destroyed"
	Revoked   = "revoked"
)

const (
	ProcessAttack     = "process"
	NetworkAttack     = "network"
	StressAttack      = "stress"
	DiskAttack        = "disk"
	DiskServerAttack  = "disk-server"
	ClockAttack       = "clock"
	HostAttack        = "host"
	JVMAttack         = "jvm"
	KafkaAttack       = "kafka"
	RedisAttack       = "redis"
	FileAttack        = "file"
	HTTPAttack        = "http"
	VMAttack          = "vm"
	UserDefinedAttack = "userDefined"
)

const (
	ServerMode  = "svr"
	CommandMode = "cmd"
)

// ExperimentStore defines operations for working with experiments
type ExperimentStore interface {
	List(ctx context.Context) ([]*Experiment, error)
	ListByLaunchMode(ctx context.Context, mode string) ([]*Experiment, error)
	ListByConditions(ctx context.Context, conds *SearchCommand) ([]*Experiment, error)
	ListByStatus(ctx context.Context, status string) ([]*Experiment, error)
	FindByUid(ctx context.Context, uid string) (*Experiment, error)
	Set(ctx context.Context, exp *Experiment) error
	CreateIfAvailable(ctx context.Context, exp *Experiment) error
	ActiveDNS(ctx context.Context) ([]*Experiment, error)
	SaveNetwork(ctx context.Context, exp *Experiment, change *NetworkRuleChange) error
	UpdateByID(ctx context.Context, id uint, status, msg, command string) error
	Update(ctx context.Context, uid, status, msg string, command string) error
}

// Experiment represents an experiment instance.
type Experiment struct {
	ID uint `gorm:"primary_key" json:"id"`
	//revive:disable-next-line:var-naming Preserve the public experiment field.
	Uid       string    `gorm:"index:uid" json:"uid"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Status    string    `json:"status"`
	Message   string    `json:"error"`
	// TODO: need to improve
	Kind           string `json:"kind"`
	Action         string `json:"action"`
	RecoverCommand string `json:"recover_command"`
	LaunchMode     string `json:"launch_mode"`

	// NetworkPending marks an unfinished rule or DNS change.
	// NetworkRun identifies the scheduled run that owns the host changes.
	NetworkPending bool   `json:"-"`
	NetworkRun     string `json:"-"`
	// ResolverOriginal is NULL for experiments created before resolver snapshots.
	ResolverOriginal []byte `json:"-"`

	cachedRequestCommand AttackConfig
}

// ManagesNetworkState covers actions that reserve shared host resources.
func (exp *Experiment) ManagesNetworkState() bool {
	return exp.UsesNetworkRules() || exp.Kind == NetworkAttack && exp.Action == NetworkDNSAction
}

func (exp *Experiment) UsesNetworkRules() bool {
	if exp.Kind != NetworkAttack {
		return false
	}
	cmd := NetworkCommand{CommonAttackConfig: CommonAttackConfig{Action: exp.Action}}
	return cmd.NeedApplyTC() || exp.Action == NetworkPartitionAction
}

func (exp *Experiment) GetRequestCommand() (AttackConfig, error) {
	if exp.cachedRequestCommand != nil {
		return exp.cachedRequestCommand, nil
	}

	attackConfig := GetAttackByKind(exp.Kind)
	if attackConfig == nil {
		return nil, perr.Errorf("chaos experiment kind %s not found", exp.Kind)
	}

	if err := json.Unmarshal([]byte(exp.RecoverCommand), attackConfig); err != nil {
		return nil, err
	}
	exp.cachedRequestCommand = *attackConfig
	return *attackConfig, nil
}

func GetAttackByKind(kind string) *AttackConfig {
	var attackConfig AttackConfig
	switch kind {
	case ProcessAttack:
		attackConfig = &ProcessCommand{}
	case NetworkAttack:
		attackConfig = &NetworkCommand{}
	case HostAttack:
		attackConfig = &HostCommand{}
	case StressAttack:
		attackConfig = &StressCommand{}
	case DiskAttack:
		attackConfig = &DiskAttackConfig{}
	case DiskServerAttack:
		attackConfig = &DiskAttackConfig{}
	case JVMAttack:
		attackConfig = &JVMCommand{}
	case ClockAttack:
		attackConfig = &ClockOption{}
	case KafkaAttack:
		attackConfig = &KafkaCommand{}
	case RedisAttack:
		attackConfig = &RedisCommand{}
	case FileAttack:
		attackConfig = &FileCommand{}
	case HTTPAttack:
		attackConfig = &HTTPAttackConfig{}
	case VMAttack:
		attackConfig = &VMOption{}
	case UserDefinedAttack:
		attackConfig = &UserDefinedOption{}
	default:
		return nil
	}

	return &attackConfig
}

// DecodeAttackConfig creates an independent configuration from a recovery snapshot.
func DecodeAttackConfig(kind, data string) (AttackConfig, error) {
	if strings.TrimSpace(data) == "null" {
		return nil, perr.New("recovery command is null")
	}
	exp := Experiment{Kind: kind, RecoverCommand: data}
	config, err := exp.GetRequestCommand()
	if err != nil {
		return nil, err
	}
	if config.AttackKind() != kind {
		return nil, perr.Errorf("recovery command kind %q does not match %q", config.AttackKind(), kind)
	}
	if kafka, ok := config.(*KafkaCommand); ok && kafka.OriginModeOfFiles == nil {
		kafka.OriginModeOfFiles = make(map[string]uint32)
	}
	if httpConfig, ok := config.(*HTTPAttackConfig); ok && httpConfig.Logger.GetSink() == nil {
		httpConfig.Logger = zapr.NewLogger(log.L()).WithName("HTTP Attack")
	}
	return config, nil
}
