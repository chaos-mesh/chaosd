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

package chaosd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestGenerateRuleData(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	testCases := []struct {
		cmd      *core.JVMCommand
		ruleData string
	}{
		{
			&core.JVMCommand{
				Name:           "test",
				Pid:            1234,
				Action:         core.JVMExceptionAction,
				Class:          "testClass",
				Method:         "testMethod",
				ThrowException: "java.io.IOException(\"BOOM\")",
			},
			"\nRULE test\nCLASS testClass\nMETHOD testMethod\nAT ENTRY\nIF true\nDO\n\tthrow new java.io.IOException(\"BOOM\");\nENDRULE\n",
		},
		{
			&core.JVMCommand{
				Name:        "test",
				Pid:         1234,
				Action:      core.JVMReturnAction,
				Class:       "testClass",
				Method:      "testMethod",
				ReturnValue: "\"test\"",
			},
			"\nRULE test\nCLASS testClass\nMETHOD testMethod\nAT ENTRY\nIF true\nDO\n\treturn \"test\";\nENDRULE\n",
		},
		{
			&core.JVMCommand{
				Name:            "test",
				Pid:             1234,
				Action:          core.JVMLatencyAction,
				Class:           "testClass",
				Method:          "testMethod",
				LatencyDuration: 5000,
			},
			"\nRULE test\nCLASS testClass\nMETHOD testMethod\nAT ENTRY\nIF true\nDO\n\tThread.sleep(5000L);\nENDRULE\n",
		},
		{
			&core.JVMCommand{
				Name:     "test",
				Pid:      1234,
				Action:   core.JVMStressAction,
				CPUCount: 1,
			},
			"\nRULE test\nCLASS org.chaos_mesh.chaos_agent.TriggerThread\nMETHOD triggerFunc\nHELPER org.chaos_mesh.byteman.helper.StressHelper\nAT ENTRY\nBIND flag:boolean=true;\nIF true\nDO\n\tinjectCPUStress(\"test\", 1);\nENDRULE\n",
		},
		{
			&core.JVMCommand{
				Name:       "test",
				Pid:        1234,
				Action:     core.JVMStressAction,
				MemoryType: "heap",
			},
			"\nRULE test\nCLASS org.chaos_mesh.chaos_agent.TriggerThread\nMETHOD triggerFunc\nHELPER org.chaos_mesh.byteman.helper.StressHelper\nAT ENTRY\nBIND flag:boolean=true;\nIF true\nDO\n\tinjectMemStress(\"test\", \"heap\");\nENDRULE\n",
		},
		{
			&core.JVMCommand{
				Name:   "test",
				Pid:    1234,
				Action: core.JVMGCAction,
			},
			"\nRULE test\nCLASS org.chaos_mesh.chaos_agent.TriggerThread\nMETHOD triggerFunc\nHELPER org.chaos_mesh.byteman.helper.GCHelper\nAT ENTRY\nBIND flag:boolean=true;\nIF true\nDO\n\tgc();\nENDRULE\n",
		},
		{
			&core.JVMCommand{
				Name:                  "test",
				Pid:                   1234,
				Action:                core.JVMMySQLAction,
				MySQLConnectorVersion: "8",
				Database:              "test",
				Table:                 "t1",
				SQLType:               "select",
				ThrowException:        "BOOM",
			},
			"\nRULE test\nCLASS com.mysql.cj.NativeSession\nMETHOD execSQL\nHELPER org.chaos_mesh.byteman.helper.SQLHelper\nAT ENTRY\nBIND flag:boolean=matchDBTable(\"\", $2, \"test\", \"t1\", \"select\");\nIF flag\nDO\n\tthrow new com.mysql.cj.exceptions.CJException(\"BOOM\");\nENDRULE\n",
		},
		{
			&core.JVMCommand{
				Name:                  "test",
				Pid:                   1234,
				Action:                core.JVMMySQLAction,
				MySQLConnectorVersion: "8",
				Database:              "test",
				Table:                 "t1",
				SQLType:               "select",
				LatencyDuration:       5000,
			},
			"\nRULE test\nCLASS com.mysql.cj.NativeSession\nMETHOD execSQL\nHELPER org.chaos_mesh.byteman.helper.SQLHelper\nAT ENTRY\nBIND flag:boolean=matchDBTable(\"\", $2, \"test\", \"t1\", \"select\");\nIF flag\nDO\n\tThread.sleep(5000L);\nENDRULE\n",
		},
	}

	for _, testCase := range testCases {
		ruleData, err := generateRuleData(testCase.cmd)
		g.Expect(err).ShouldNot(gomega.HaveOccurred())
		g.Expect(ruleData).Should(gomega.Equal(testCase.ruleData))
	}
}

func TestJVMAttackExecutesBytemanDirectly(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	logFile := filepath.Join(dir, "byteman.log")
	bytemanHome := filepath.Join(dir, "byteman home")
	rulePath := filepath.Join(dir, "rule $(touch injected).btm")
	require.NoError(t, os.WriteFile(rulePath, []byte("RULE r\nENDRULE\n"), 0600))

	script := "#!/bin/sh\nprintf '%s' \"$(basename \"$0\")\" >> \"$CHAOSD_BYTEMAN_LOG\"\nfor arg in \"$@\"; do printf '|%s' \"$arg\" >> \"$CHAOSD_BYTEMAN_LOG\"; done\nprintf '\\n' >> \"$CHAOSD_BYTEMAN_LOG\"\n"
	for _, name := range []string{"bminstall.sh", "bmsubmit.sh"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(script), 0700))
	}
	t.Setenv("CHAOSD_BYTEMAN_LOG", logFile)
	t.Setenv("BYTEMAN_HOME", bytemanHome)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	cmd := core.NewJVMCommand()
	cmd.Action = core.JVMRuleFileAction
	cmd.Pid = 4321
	cmd.Port = 9288
	cmd.RuleFile = rulePath

	require.NoError(t, JVMAttack.Attack(cmd, Environment{}))
	exp := core.Experiment{Kind: core.JVMAttack, RecoverCommand: cmd.RecoverData()}
	require.NoError(t, JVMAttack.Recover(exp, Environment{}))

	require.NoFileExists(t, filepath.Join(dir, "injected"))
	logged, err := os.ReadFile(logFile)
	require.NoError(t, err)
	lines := string(logged)
	require.Contains(t, lines, "bminstall.sh|-b|-Dorg.jboss.byteman.transform.all|-Dorg.jboss.byteman.verbose|-Dorg.jboss.byteman.compileToBytecode|-p|9288|4321\n")
	require.Contains(t, lines, "bmsubmit.sh|-p|9288|-b|"+filepath.Join(bytemanHome, "lib", "byteman-helper.jar")+"\n")
	require.Contains(t, lines, "bmsubmit.sh|-p|9288|-l|"+rulePath+"\n")
	require.Contains(t, lines, "bmsubmit.sh|-p|9288|-u|")
}
