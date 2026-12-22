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
	"testing"

	"github.com/onsi/gomega"
)

func TestJVMValidateWithoutDefaults(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	cmd := NewJVMCommand()
	cmd.Pid, cmd.Action = 1, JVMReturnAction
	cmd.Class, cmd.Method, cmd.Name = " C ", " m ", " my-rule "

	g.Expect(cmd.Validate()).To(gomega.Succeed())
	g.Expect(cmd.Class).To(gomega.Equal("C"))
	g.Expect(cmd.Method).To(gomega.Equal("m"))
	g.Expect(cmd.Name).To(gomega.Equal("my-rule"))

	cmd.Class = " "
	g.Expect(cmd.Validate()).To(gomega.MatchError("class not provided"))
	cmd.Class, cmd.Method = "C", " "
	g.Expect(cmd.Validate()).To(gomega.MatchError("method not provided"))
	cmd.Method, cmd.Name = "m", " "
	g.Expect(cmd.Validate()).To(gomega.MatchError("name must not be blank"))
}

func TestJVMCommand(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	testCases := []struct {
		cmd    *JVMCommand
		errMsg string
	}{
		{&JVMCommand{Pid: 1, Action: JVMStressAction, CPUCount: -1, MemoryType: "heap"}, "cpu-count"},
		{&JVMCommand{Pid: 1, Action: JVMStressAction, MemoryType: "invalid"}, "mem-type"},
		{&JVMCommand{Pid: 1, Action: JVMStressAction, MemoryType: "stack"}, ""},
		{&JVMCommand{Pid: 1, Action: JVMLatencyAction, Class: "C", Method: "m", LatencyDuration: -1}, "latency"},
		{&JVMCommand{Pid: 1, Action: JVMReturnAction, Class: "C", Method: "m"}, ""},
		{&JVMCommand{Pid: 1, Action: JVMReturnAction, Class: "C", Method: "m", ReturnValue: "0"}, ""},
		{&JVMCommand{Pid: 1, Action: JVMMySQLAction, MySQLConnectorVersion: "7", ThrowException: "error"}, "connector"},
		{&JVMCommand{Pid: 1, Action: JVMMySQLAction, MySQLConnectorVersion: "5", LatencyDuration: -1}, "latency"},
		{&JVMCommand{Pid: 1, Action: JVMMySQLAction, MySQLConnectorVersion: "8", ThrowException: "error"}, ""},
		{
			&JVMCommand{},
			"pid must be positive",
		},
		{
			&JVMCommand{
				Pid: 1234,
			},
			"action not provided",
		},
		{
			&JVMCommand{
				Pid:    1234,
				Action: "test",
			},
			"action test not supported",
		},
		{
			&JVMCommand{
				Pid:    1234,
				Action: JVMLatencyAction,
			},
			"class not provided",
		},
		{
			&JVMCommand{
				Pid:    1234,
				Action: JVMExceptionAction,
				Class:  "test",
			},
			"method not provided",
		},
		{
			&JVMCommand{
				Pid:    1234,
				Action: JVMExceptionAction,
				Class:  "test",
				Method: "test",
			},
			"exception is required",
		},
		{
			&JVMCommand{
				Pid:    1234,
				Action: JVMStressAction,
			},
			"must set one of cpu-count and mem-type",
		},
		{
			&JVMCommand{
				Pid:        1234,
				Action:     JVMStressAction,
				CPUCount:   1,
				MemoryType: "heap",
			},
			"inject stress on both CPU and memory is not support now",
		},
		{
			&JVMCommand{
				Pid:      1234,
				Action:   JVMStressAction,
				CPUCount: 1,
			},
			"",
		},
	}

	for _, testCase := range testCases {
		testCase.cmd.Port = NewJVMCommand().Port
		testCase.cmd.CompleteDefaults()
		err := testCase.cmd.Validate()
		if len(testCase.errMsg) == 0 {
			g.Expect(err).ShouldNot(gomega.HaveOccurred())
		} else {
			g.Expect(err.Error()).Should(gomega.ContainSubstring(testCase.errMsg))
		}
	}
}

func TestJVMCommandString(t *testing.T) {
	for _, action := range []string{JVMLatencyAction, JVMExceptionAction, JVMReturnAction, JVMStressAction, JVMGCAction, JVMRuleFileAction, JVMRuleDataAction, JVMMySQLAction} {
		command := NewJVMCommand()
		command.Action = action
		if got := command.String(); got != action {
			t.Errorf("action %q: String() = %q", action, got)
		}
	}
}
