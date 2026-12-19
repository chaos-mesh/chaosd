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

package chaosd

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestStressCommandArgs(t *testing.T) {
	mem := core.NewStressCommand()
	mem.Action, mem.Workers, mem.Size, mem.Time = core.StressMemAction, 2, "100MiB", "5s"
	tool, args, err := stressCommandArgs(mem)
	require.NoError(t, err)
	require.Equal(t, "memStress", tool)
	require.Equal(t, []string{"--workers", "2", "--size", "100MiB", "--time", "5s"}, args)

	cpu := core.NewStressCommand()
	cpu.Action, cpu.Workers, cpu.Load = core.StressCPUAction, -1, 50
	cpu.Options = []string{"--timeout 5s"}
	tool, args, err = stressCommandArgs(cpu)
	require.NoError(t, err)
	require.Equal(t, "stress-ng", tool)
	require.Equal(t, []string{"--cpu-load-slice", "10", "--cpu-method", "sqrt", "--cpu", "-1", "--cpu-load", "50", "--timeout", "5s"}, args)
}
