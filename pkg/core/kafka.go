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

package core

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

type KafkaAttackAction string

const (
	// Kafka actions
	KafkaFillAction  KafkaAttackAction = "fill"
	KafkaFloodAction KafkaAttackAction = "flood"
	KafkaIOAction    KafkaAttackAction = "io"
)

type KafkaAuthMechanism string

const (
	SaslPlain          KafkaAuthMechanism = "sasl/plain"
	SaslScream256      KafkaAuthMechanism = "sasl/scram-sha-256"
	SaslScram512       KafkaAuthMechanism = "sasl/scram-sha-512"
	AuthMechanismEmpty KafkaAuthMechanism = ""
)

var _ AttackConfig = &KafkaCommand{}

type KafkaCommand struct {
	CommonAttackConfig

	// global options
	Action KafkaAttackAction `json:"action"`
	Topic  string            `json:"topic,omitempty"`

	// Broker and authentication options for all actions
	Host          string `json:"host,omitempty"`
	Port          uint16 `json:"port,omitempty"`
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	AuthMechanism string `json:"authMechanism,omitempty"`

	// options for fill and flood
	MessageSize uint `json:"messageSize,omitempty"`

	// options for fill attack
	MaxBytes      uint64 `json:"maxBytes,omitempty"`
	ReloadCommand string `json:"reloadCommand,omitempty"`

	// options for flood attack
	Threads uint `json:"threads,omitempty"`

	// options for fill and io attack
	ConfigFile string `json:"configFile,omitempty"`

	// options for io attack
	NonReadable bool `json:"nonReadable,omitempty"`
	NonWritable bool `json:"nonWritable,omitempty"`

	// Recovery data for io and fill.
	OriginModeOfFiles       map[string]uint32       `json:"originModeOfFiles,omitempty"`
	OriginConfig            string                  `json:"originConfig,omitempty"`
	OriginConfigPermissions *KafkaConfigPermissions `json:"originConfigPermissions,omitempty" swaggerignore:"true"`
}

// KafkaConfigPermissions records the permissions of the file whose contents were saved.
type KafkaConfigPermissions struct {
	Mode os.FileMode `json:"mode"`
	UID  uint32      `json:"uid"`
	GID  uint32      `json:"gid"`
}

func (c *KafkaCommand) Validate() error {
	if err := c.CommonAttackConfig.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(c.Topic) == "" {
		return errors.New("topic is required")
	}
	if strings.TrimSpace(c.Host) == "" || c.Port == 0 {
		return errors.New("broker host and port are required")
	}
	if err := c.validateAuthMechanism(); err != nil {
		return err
	}
	if c.Action == KafkaFillAction || c.Action == KafkaFloodAction {
		if c.MessageSize == 0 || c.MessageSize > math.MaxInt {
			return errors.New("messageSize must be a positive integer that fits in int")
		}
	}
	switch c.Action {
	case KafkaFillAction:
		if c.MaxBytes == 0 {
			return errors.New("maxBytes must be positive")
		}
		if strings.TrimSpace(c.ReloadCommand) == "" {
			return errors.New("reloadCommand is required")
		}
		if err := validateConfigFile(c.ConfigFile, "configFile", os.O_RDONLY); err != nil {
			return err
		}
		// Fill replaces the target, leaving the symlink in place.
		target, err := filepath.EvalSymlinks(c.ConfigFile)
		if err != nil {
			return errors.Wrap(err, "configFile")
		}
		return validateConfigDirectory(target, "Kafka")
	case KafkaFloodAction:
		if c.Threads == 0 || c.Threads > math.MaxInt {
			return errors.New("threads must be a positive integer that fits in int")
		}
	case KafkaIOAction:
		if !c.NonReadable && !c.NonWritable {
			return errors.New("at least one of non-readable or non-writable is required")
		}
		return validateConfigFile(c.ConfigFile, "configFile", os.O_RDONLY)
	default:
		return errors.Errorf("invalid action: %s", c.Action)
	}
	return nil
}

func (c *KafkaCommand) validateAuthMechanism() error {
	if c.Username != "" && c.AuthMechanism == "" {
		return errors.New("auth mechanism is required")
	}

	switch KafkaAuthMechanism(c.AuthMechanism) {
	case SaslPlain, SaslScram512, SaslScream256, AuthMechanismEmpty:
		return nil
	default:
		return errors.Errorf("invalid auth mechanism: %s", c.AuthMechanism)
	}
}

func (c KafkaCommand) String() string {
	return string(c.Action)
}

func (c *KafkaCommand) RecoverData() string {
	data, _ := json.Marshal(c)
	return string(data)
}

func (c *KafkaCommand) CompleteDefaults() {
	c.CommonAttackConfig.CompleteDefaults()
}

func NewKafkaCommand() *KafkaCommand {
	return &KafkaCommand{
		Kind:              KafkaAttack,
		OriginModeOfFiles: make(map[string]uint32),
	}
}
