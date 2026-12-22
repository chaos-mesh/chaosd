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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/zapr"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/tproxyconfig"
	"github.com/pingcap/errors"
)

const (
	TargetRequest  tproxyconfig.PodHttpChaosTarget = "Request"
	TargetResponse tproxyconfig.PodHttpChaosTarget = "Response"
)

const (
	HTTPAbortAction   = "abort"
	HTTPDelayAction   = "delay"
	HTTPConfigAction  = "config"
	HTTPRequestAction = "request"
)

var _ AttackConfig = &HTTPAttackConfig{}

type HTTPAttackConfig struct {
	CommonAttackConfig
	Config   tproxyconfig.Config
	ProxyPID int

	Logger logr.Logger

	HTTPRequestConfig
}

func (c HTTPAttackConfig) RecoverData() string {
	data, _ := json.Marshal(c)
	return string(data)
}

type HTTPAttackOption struct {
	CommonAttackConfig

	ProxyPorts []uint `json:"proxy_ports,omitempty"`
	Target     string `json:"target,omitempty"`
	Port       *int32 `json:"port,omitempty"`
	Path       string `json:"path,omitempty"`
	Method     string `json:"method,omitempty"`
	Code       string `json:"code,omitempty"`
	Abort      *bool  `json:"abort,omitempty"`
	Delay      string `json:"delay,omitempty"`

	FilePath string `json:"file_path,omitempty"`

	HTTPRequestConfig `json:",inline"`
}

type HTTPRequestConfig struct {
	// used for HTTP request, now only support GET
	URL            string `json:"url,omitempty"`
	EnableConnPool bool   `json:"enable-conn-pool,omitempty"`
	Count          int    `json:"count,omitempty"`
}

func NewHTTPAttackOption() *HTTPAttackOption {
	return &HTTPAttackOption{
		Kind: HTTPAttack,
	}
}

func (o *HTTPAttackOption) PreProcess() (*HTTPAttackConfig, error) {
	// Requests finish after count GETs and need no recovery timer.
	if o.Action == HTTPRequestAction && o.Duration == "" {
		if err := trimOptional("schedule", &o.Schedule); err != nil {
			return nil, err
		}
	} else if err := o.Validate(); err != nil {
		return nil, err
	}
	var c tproxyconfig.Config
	zapLogger, err := zap.NewDevelopment()
	if err != nil {
		return nil, err
	}
	logger := zapr.NewLogger(zapLogger).WithName("HTTP Attack")
	switch o.Action {
	case HTTPAbortAction, HTTPDelayAction:
		o.Target = strings.TrimSpace(o.Target)
		target := tproxyconfig.PodHttpChaosTarget(o.Target)
		if target != TargetRequest && target != TargetResponse {
			return nil, errors.New("HTTP Attack Target must be Request or Response")
		}
		rule := tproxyconfig.PodHttpChaosBaseRule{Target: target}
		if o.Path != "" {
			rule.Selector.Path = &o.Path
		}
		if err := trimOptional("method", &o.Method); err != nil {
			return nil, err
		}
		if o.Method != "" {
			rule.Selector.Method = &o.Method
		}
		if o.Code != "" {
			code, err := strconv.Atoi(strings.TrimSpace(o.Code))
			if err != nil || code < 100 || code > 599 {
				return nil, errors.New("code must be an HTTP status between 100 and 599")
			}
			codeI32 := int32(code)
			rule.Selector.Code = &codeI32
		}
		if o.Port != nil && (*o.Port < 1 || *o.Port > 65535) {
			return nil, errors.New("port must be between 1 and 65535")
		}
		rule.Selector.Port = o.Port
		abort := o.Action == HTTPAbortAction
		if o.Abort != nil && *o.Abort != abort {
			return nil, errors.Errorf("abort conflicts with action %s", o.Action)
		}
		if abort {
			rule.Actions.Abort = &abort
		} else {
			o.Delay = strings.TrimSpace(o.Delay)
			rule.Actions.Delay = &o.Delay
		}
		ports := make([]uint32, len(o.ProxyPorts))
		for i, port := range o.ProxyPorts {
			if port < 1 || port > 65535 {
				return nil, errors.New("proxy_ports must be between 1 and 65535")
			}
			ports[i] = uint32(port)
		}
		c.ProxyPorts = ports
		c.Rules = []tproxyconfig.PodHttpChaosBaseRule{rule}
	case HTTPConfigAction:
		b, err := os.ReadFile(o.FilePath)
		if err != nil {
			return nil, errors.Wrap(err, "read HTTP attack config file")
		}

		ext := filepath.Ext(o.FilePath)
		switch ext {
		case ".json":
			err := json.Unmarshal(b, &c)
			if err != nil {
				return nil, errors.Wrap(err, "json unmarshal HTTP attack config file")
			}
		default:
			return nil, errors.Errorf("ext: %s, is not support", ext)
		}
	case HTTPRequestAction:
		o.URL = strings.TrimSpace(o.URL)
		if o.URL == "" {
			return nil, errors.New("URL is required")
		}
		if o.Count <= 0 {
			return nil, errors.New("request count must be positive")
		}
	default:
		return nil, errors.Errorf("unsupported action: %s", o.Action)
	}
	if len(c.ProxyPorts) == 0 && o.Action != HTTPRequestAction {
		return nil, errors.New("proxy_ports is not an option, you must offer it")
	}

	// tproxy accepts integer units, but not Go's fractional or µs notation.
	for i := range c.Rules {
		actions := &c.Rules[i].Actions
		if actions.Delay == nil {
			continue
		}
		delay, err := time.ParseDuration(*actions.Delay)
		if err != nil && o.Action == HTTPConfigAction {
			// Native proxy files can also use units outside Go's grammar.
			continue
		}
		if err != nil || delay < 0 {
			return nil, errors.New("HTTP delay must be a non-negative duration")
		}
		value := strconv.FormatInt(delay.Nanoseconds(), 10) + "ns"
		if delay%time.Millisecond == 0 {
			value = strconv.FormatInt(delay.Milliseconds(), 10) + "ms"
		}
		actions.Delay = &value
	}

	return &HTTPAttackConfig{
		CommonAttackConfig: o.CommonAttackConfig,
		Config:             c,
		Logger:             logger,
		HTTPRequestConfig:  o.HTTPRequestConfig,
	}, nil
}
