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
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestVMAttackExecutesVirshDirectly(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "virsh.log")
	sentinel := filepath.Join(dir, "injected")
	script := "#!/bin/sh\nprintf '%s|%s|%s\\n' \"$1\" \"$2\" \"$3\" >> \"$CHAOSD_VIRSH_LOG\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "virsh"), []byte(script), 0700))
	t.Setenv("CHAOSD_VIRSH_LOG", logFile)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	vmName := "--vm1; touch " + sentinel
	opt := core.NewVMOption()
	opt.Action = core.VMAction
	opt.VMName = vmName

	require.NoError(t, VMAttack.Attack(opt, Environment{}))
	exp := core.Experiment{Kind: core.VMAttack, RecoverCommand: opt.RecoverData()}
	require.NoError(t, VMAttack.Recover(exp, Environment{}))

	require.NoFileExists(t, sentinel)
	logged, err := os.ReadFile(logFile)
	require.NoError(t, err)
	require.Equal(t, "destroy|--|"+vmName+"\nstart|--|"+vmName+"\n", string(logged))
}
