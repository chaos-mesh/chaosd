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

package main

import (
	"testing"

	"github.com/spf13/cobra"

	"github.com/chaos-mesh/chaosd/cmd/recover"
	"github.com/chaos-mesh/chaosd/cmd/search"
	"github.com/chaos-mesh/chaosd/cmd/server"
	"github.com/chaos-mesh/chaosd/cmd/version"
)

func TestCommandPositionalArgs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		newFn func() *cobra.Command
		args  []string
		valid bool
	}{
		{"server extra bool arg", server.NewServerCommand, []string{"--enable-pprof", "false"}, false},
		{"server valid", server.NewServerCommand, []string{"--enable-pprof=false"}, true},
		{"version extra arg", version.NewVersionCommand, []string{"extra"}, false},
		{"version valid", version.NewVersionCommand, nil, true},
		{"recover missing arg", recover.NewRecoverCommand, nil, false},
		{"recover extra arg", recover.NewRecoverCommand, []string{"uid-1", "uid-2"}, false},
		{"recover valid", recover.NewRecoverCommand, []string{"uid-1"}, true},
		{"recover all only", recover.NewRecoverCommand, []string{"--all"}, true},
		{"recover all with kind", recover.NewRecoverCommand, []string{"--all", "--kind", "network"}, false},
		{"search extra args", search.NewSearchCommand, []string{"uid-1", "uid-2"}, false},
		{"search bool flag extra arg", search.NewSearchCommand, []string{"--all", "false"}, false},
		{"search uid with status", search.NewSearchCommand, []string{"--status", "success", "uid-1"}, false},
		{"search uid only", search.NewSearchCommand, []string{"uid-1"}, true},
		{"search all only", search.NewSearchCommand, []string{"--all"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := tc.newFn()
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			ran := false
			cmd.Run = func(*cobra.Command, []string) { ran = true }
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if (err == nil) != tc.valid || ran != tc.valid {
				t.Errorf("args %q: ran=%v, err=%v", tc.args, ran, err)
			}
		})
	}
}
