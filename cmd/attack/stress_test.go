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

	"go.uber.org/fx"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestStressMemFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		workers int
		ramp    string
	}{
		{name: "long", args: []string{"--workers", "2", "--size", "100M", "--time", "5s"}, workers: 2, ramp: "5s"},
		{name: "short", args: []string{"-w", "2", "-s", "100M"}, workers: 2, ramp: "0s"},
		{name: "default", args: []string{"--size", "100M"}, workers: 1, ramp: "0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := core.NewStressCommand()
			cmd := NewStressMemCommand(fx.Options(), o)
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			if o.Workers != tc.workers {
				t.Fatalf("workers = %d, want %d", o.Workers, tc.workers)
			}
			if o.Time != tc.ramp {
				t.Fatalf("time = %q, want %q", o.Time, tc.ramp)
			}
			if o.Size != "100M" {
				t.Fatalf("size = %q, want 100M", o.Size)
			}
		})
	}
}

func TestStressMemSizeArguments(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		valid bool
	}{
		{[]string{"--size", "100"}, true},
		{[]string{"--size", "100MiB"}, true},
		{[]string{"--size", "25%"}, false},
		{[]string{"--size", "100MiB", "--time="}, false},
		{[]string{"--size", "100MiB", "--time", "500us"}, true},
		{[]string{"--size", "100MiB", "--options", "--time 5s"}, false},
		{[]string{"--size", "100MiB", "-o", "--size=25%"}, false},
		{[]string{"--size", "100 MiB"}, false},
		{[]string{"--size", " 100MiB"}, false},
		{[]string{"--size", "100", "MiB"}, false},
	} {
		options := core.NewStressCommand()
		cmd := NewStressMemCommand(fx.Options(), options)
		if err := cmd.ParseFlags(tc.args); err != nil {
			t.Fatal(err)
		}
		err := cmd.ValidateArgs(cmd.Flags().Args())
		if err == nil {
			options.Action = core.StressMemAction
			err = options.Validate()
		}
		if (err == nil) != tc.valid {
			t.Errorf("args %q: expected valid=%t, got %v", tc.args, tc.valid, err)
		}
	}
}

func TestStressAttackMemFlags(t *testing.T) {
	uid := ""
	cmd := NewStressAttackCommand(&uid)
	mem, args, err := cmd.Find([]string{"mem", "--workers", "2", "--size", "100M"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	workers, err := mem.Flags().GetInt("workers")
	if err != nil {
		t.Fatal(err)
	}
	if workers != 2 {
		t.Fatalf("workers = %d, want 2", workers)
	}
	size, err := mem.Flags().GetString("size")
	if err != nil {
		t.Fatal(err)
	}
	if size != "100M" {
		t.Fatalf("size = %q, want 100M", size)
	}
}

func TestStressCPURequiredFlags(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		valid bool
	}{
		{[]string{"--load", "50"}, false},
		{[]string{"--workers", "1"}, false},
		{[]string{"-l", "50", "-w", "1"}, true},
	} {
		var uid string
		cpu, args, err := NewStressAttackCommand(&uid).Find(append([]string{"cpu"}, tc.args...))
		if err != nil {
			t.Fatal(err)
		}
		if err := cpu.ParseFlags(args); err != nil {
			t.Fatal(err)
		}
		if err := cpu.ValidateRequiredFlags(); (err == nil) != tc.valid {
			t.Errorf("args %v: expected valid=%t, got %v", tc.args, tc.valid, err)
		}
	}
}
