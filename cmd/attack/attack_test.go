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

package attack

import (
	"testing"

	"github.com/spf13/cobra"
	"go.uber.org/fx"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestAttackUID(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		valid bool
	}{
		{nil, true},
		{[]string{"--uid", "12345678-1234-4abc-8000-000000000001"}, true},
		{[]string{"--uid=demo"}, false},
		{[]string{"--uid="}, false},
	} {
		cmd := NewAttackCommand()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		ran := false
		cmd.AddCommand(&cobra.Command{Use: "probe", Run: func(*cobra.Command, []string) { ran = true }})
		cmd.SetArgs(append([]string{"probe"}, tc.args...))
		err := cmd.Execute()
		if (err == nil) != tc.valid || ran != tc.valid {
			t.Errorf("args %q: ran=%v, err=%v", tc.args, ran, err)
		}
	}
}

func TestAttackFlagGuards(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		valid bool
	}{
		{[]string{"--fallocate=false"}, true},
		{[]string{"--fallocate", "false"}, false},
		{[]string{"--path", "/tmp/a"}, true},
		{[]string{"--path", ""}, false},
		{[]string{"--dns-server", ""}, false},
		{[]string{"--dns-domain-name", ""}, false},
		{[]string{"--dns-ip", ""}, false},
	} {
		cmd := NewAttackCommand()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		ran := false
		probe := &cobra.Command{Use: "probe", Run: func(*cobra.Command, []string) { ran = true }}
		probe.Flags().Bool("fallocate", true, "")
		probe.Flags().String("path", "", "")
		probe.Flags().String("dns-server", "", "")
		probe.Flags().String("dns-domain-name", "", "")
		probe.Flags().String("dns-ip", "", "")
		cmd.AddCommand(probe)
		cmd.SetArgs(append([]string{"probe"}, tc.args...))
		err := cmd.Execute()
		if (err == nil) != tc.valid || ran != tc.valid {
			t.Errorf("args %q: ran=%v, err=%v", tc.args, ran, err)
		}
	}
}

func TestJVMLatencyFlags(t *testing.T) {
	for _, newCmd := range []func(fx.Option, *core.JVMCommand) *cobra.Command{NewJVMLatencyCommand, NewJVMMySQLCommand} {
		for value, want := range map[string]int{"500": 500, "1.5s": 1500, "1m30s": 90000, "100us": 1} {
			options := core.NewJVMCommand()
			cmd := newCmd(fx.Options(), options)
			if err := cmd.ParseFlags([]string{"--latency", value}); err != nil || options.LatencyDuration != want {
				t.Errorf("%s --latency %s: got %d ms, err %v", cmd.Name(), value, options.LatencyDuration, err)
			}
		}
	}
}

func TestSubcommandDefaults(t *testing.T) {
	root := NewAttackCommand()
	for _, tc := range []struct {
		path []string
		flag string
		want string
	}{
		{[]string{"kafka", "fill"}, "size", "4096"},
		{[]string{"kafka", "flood"}, "size", "1024"},
		{[]string{"kafka", "fill"}, "config", "/etc/kafka/server.properties"},
		{[]string{"network", "dns"}, "dns-server", ""},
		{[]string{"network", "down"}, "duration", ""},
		{[]string{"network", "flood"}, "duration", "99999999"},
		{[]string{"network", "flood"}, "parallel", "1"},
		{[]string{"http", "request"}, "count", "1"},
		{[]string{"jvm", "mysql"}, "mysql-connector-version", ""},
		{[]string{"process", "kill"}, "signal", "9"},
		{[]string{"disk", "fill"}, "fallocate", "true"},
		{[]string{"disk", "add-payload", "write"}, "process-num", "1"},
	} {
		cmd, _, err := root.Find(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		flag := cmd.Flags().Lookup(tc.flag)
		// DefValue still shows the declared default when a sibling overwrites the bound value.
		if flag == nil || flag.Value.String() != tc.want {
			t.Errorf("%s --%s: got %v, want %q", cmd.CommandPath(), tc.flag, flag, tc.want)
		}
	}
}
