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
	"encoding/json"
	"errors"
	"strings"
)

const (
	VMAction = "vm"
)

type VMOption struct {
	CommonAttackConfig

	VMName string `json:"vm-name,omitempty"`
}

func NewVMOption() *VMOption {
	return &VMOption{
		Kind: VMAction,
	}
}

func (opt *VMOption) Validate() error {
	if strings.TrimSpace(opt.VMName) == "" {
		return errors.New("vm-name is required")
	}
	return opt.CommonAttackConfig.Validate()
}

func (opt VMOption) RecoverData() string {
	data, _ := json.Marshal(opt)

	return string(data)
}
