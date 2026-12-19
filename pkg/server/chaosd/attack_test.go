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
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/scheduler"
	"github.com/chaos-mesh/chaosd/pkg/store/dbstore"
	"github.com/chaos-mesh/chaosd/pkg/store/experiment"
)

// pidAttack records a different PID on each run, like attacks that start a process.
type pidAttack struct {
	nextPid   int32
	recovered []int32
	configs   []*core.StressCommand
}

func (a *pidAttack) Attack(options core.AttackConfig, _ Environment) error {
	a.nextPid++
	config := options.(*core.StressCommand)
	if config.StressngPid != 0 || config.Options[0] != "original" {
		return errors.New("previous run changed the template")
	}
	a.configs = append(a.configs, config)
	config.StressngPid = a.nextPid
	config.Options[0] = "modified"
	return nil
}

func (a *pidAttack) Recover(exp core.Experiment, _ Environment) error {
	config, err := exp.GetRequestCommand()
	if err != nil {
		return err
	}
	a.recovered = append(a.recovered, config.(*core.StressCommand).StressngPid)
	return nil
}

func TestScheduledRunRecoversAttackState(t *testing.T) {
	server := newRunTestServer(t)
	options := core.NewStressCommand()
	options.Action = core.StressCPUAction
	options.Options = []string{"original"}
	options.Schedule, options.Duration = "@every 1h", "1ms"
	template := options.RecoverData()
	attack := &pidAttack{}
	uid, err := server.ExecuteAttack(attack, options, core.CommandMode)
	if err != nil {
		t.Fatal(err)
	}
	job := server.Cron.Entries()[0].Job
	for range 2 {
		job.Run()
	}
	if len(attack.recovered) != 2 || attack.recovered[0] != 1 || attack.recovered[1] != 2 {
		t.Fatalf("recovered PIDs %v, want [1 2]", attack.recovered)
	}
	if attack.configs[0] == attack.configs[1] || options.RecoverData() != template {
		t.Fatal("scheduled runs reused the request configuration")
	}
	exp, err := server.expStore.FindByUid(context.Background(), uid)
	if err != nil || exp.RecoverCommand != template {
		t.Fatalf("experiment template changed: %v, %v", exp, err)
	}
	runs, err := server.ExpRun.ListByExperimentUID(context.Background(), uid)
	if err != nil || len(runs) != 2 {
		t.Fatalf("persisted runs: %v, %v", runs, err)
	}
	restored := &pidAttack{}
	factory := scheduledRunFuncs(restored, exp, Environment{AttackUid: uid})
	for _, run := range runs {
		funcs, err := factory(run, func(string) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if err := funcs.Recover(); err != nil {
			t.Fatal(err)
		}
		if run.Status != core.RunRecovered {
			t.Fatalf("run status = %s, message = %s", run.Status, run.Message)
		}
	}
	seen := map[int32]bool{}
	for _, pid := range restored.recovered {
		seen[pid] = true
	}
	if len(restored.recovered) != 2 || !seen[1] || !seen[2] || runs[0].UID == runs[1].UID {
		t.Fatalf("restored run snapshots overwritten: %v", restored.recovered)
	}
}

func newRunTestServer(t *testing.T) *Server {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "runs.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	store := experiment.NewStore(&dbstore.DB{DB: db})
	runs := experiment.NewRunStore(&dbstore.DB{DB: db})
	return NewServer(nil, store, runs, nil, nil, nil, nil, scheduler.NewScheduler(runs, store))
}

type runTestAttack struct {
	attack  func(core.AttackConfig, Environment) error
	recover func(core.Experiment, Environment) error
}

func (a runTestAttack) Attack(config core.AttackConfig, env Environment) error {
	return a.attack(config, env)
}

func (a runTestAttack) Recover(exp core.Experiment, env Environment) error {
	return a.recover(exp, env)
}

func TestScheduledRunFreshKafkaConfig(t *testing.T) {
	options := core.NewKafkaCommand()
	options.Action = core.KafkaIOAction
	exp := &core.Experiment{Kind: core.KafkaAttack, RecoverCommand: options.RecoverData()}
	if _, err := exp.GetRequestCommand(); err != nil {
		t.Fatal(err)
	}
	attack := runTestAttack{
		attack: func(config core.AttackConfig, _ Environment) error {
			kafka := config.(*core.KafkaCommand)
			if len(kafka.OriginModeOfFiles) != 0 {
				t.Fatal("previous run's original permissions leaked")
			}
			kafka.OriginModeOfFiles["file"] = 0600
			return nil
		},
		recover: func(exp core.Experiment, _ Environment) error {
			config, err := exp.GetRequestCommand()
			if err != nil {
				return err
			}
			if config.(*core.KafkaCommand).OriginModeOfFiles["file"] != 0600 {
				t.Fatal("recovery used the template cache")
			}
			return nil
		},
	}
	factory := scheduledRunFuncs(attack, exp, Environment{})
	for range 2 {
		run := exp.NewRun()
		funcs, err := factory(run, func(data string) error { run.RecoverCommand = data; return nil })
		if err != nil {
			t.Fatal(err)
		}
		if err := funcs.Attack(); err != nil {
			t.Fatal(err)
		}
		if err := funcs.Recover(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExecuteAttackInvalidUID(t *testing.T) {
	server := newRunTestServer(t)
	options := core.NewStressCommand()
	options.Action, options.UID = core.StressCPUAction, "not-a-uuid"
	attack := runTestAttack{attack: func(core.AttackConfig, Environment) error {
		t.Fatal("invalid UID reached the attack")
		return nil
	}}
	if _, err := server.ExecuteAttack(attack, options, core.CommandMode); err == nil {
		t.Fatal("expected a validation error")
	}
	if records, err := server.expStore.List(t.Context()); err != nil || len(records) != 0 {
		t.Fatalf("unexpected records %v, err=%v", records, err)
	}
}

func TestImmediateAttackKeepsRecoveryData(t *testing.T) {
	server := newRunTestServer(t)
	options := core.NewStressCommand()
	options.Action = core.StressCPUAction
	attackErr := errors.New("partial attack failed")
	attack := runTestAttack{attack: func(config core.AttackConfig, _ Environment) error {
		config.(*core.StressCommand).StressngPid = 42
		return attackErr
	}}
	uid, err := server.ExecuteAttack(attack, options, core.CommandMode)
	if !errors.Is(err, attackErr) {
		t.Fatalf("attack error = %v", err)
	}
	exp, err := server.expStore.FindByUid(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	config, err := exp.GetRequestCommand()
	if err != nil || config.(*core.StressCommand).StressngPid != 42 || exp.Status != core.Error {
		t.Fatalf("immediate recovery data: %v, %v, %v", exp, config, err)
	}
	runs, err := server.ExpRun.ListByExperimentUID(context.Background(), uid)
	if err != nil || len(runs) != 0 {
		t.Fatalf("immediate attack created runs: %v, %v", runs, err)
	}
	legacy := &core.Experiment{
		Uid: uid + "-legacy", Kind: core.StressAttack, Status: core.Success,
		RecoverCommand: `{"kind":"stress","action":"mem","size":"25%","options":["--time 1s"],"stress-ng-pid":41}`,
	}
	if err := server.expStore.Set(context.Background(), legacy); err != nil {
		t.Fatal(err)
	}
	original := StressAttack
	t.Cleanup(func() { StressAttack = original })
	recovered := false
	StressAttack = runTestAttack{recover: func(exp core.Experiment, _ Environment) error {
		config, err := exp.GetRequestCommand()
		if err != nil {
			return err
		}
		recovered = config.(*core.StressCommand).StressngPid == 41
		return nil
	}}
	if err := server.RecoverAttack(legacy.Uid); err != nil {
		t.Fatal(err)
	}
	legacy, err = server.expStore.FindByUid(context.Background(), legacy.Uid)
	if err != nil || !recovered || legacy.Status != core.Destroyed {
		t.Fatalf("old immediate experiment was not recovered: %v, %v", legacy, err)
	}
}

func TestScheduledUserDefinedPublishesBeforeWait(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CHAOSD_TEST_RECOVERED", filepath.Join(dir, "recovered"))
	options := core.NewUserDefinedOption()
	options.Schedule, options.Duration = "@every 1h", "10ms"
	options.AttackCmd = `for ((i=0; i<100; i++)); do
		if [ -f "$CHAOSD_TEST_RECOVERED" ]; then printf out; printf err >&2; exit 17; fi
		sleep .01
	done
	echo recovery-did-not-run; exit 18`
	options.RecoverCmd = `touch "$CHAOSD_TEST_RECOVERED"`
	server := newRunTestServer(t)
	uid, err := server.ExecuteAttack(UserDefinedAttack, options, core.CommandMode)
	if err != nil {
		t.Fatal(err)
	}
	server.Cron.Entries()[0].Job.Run()
	runs, err := server.ExpRun.ListByExperimentUID(context.Background(), uid)
	if err != nil || len(runs) != 1 {
		t.Fatalf("user-defined runs: %v, %v", runs, err)
	}
	if runs[0].Status != core.RunFailed || !strings.Contains(runs[0].Message, "outerr") || !strings.Contains(runs[0].Message, "exit status 17") {
		t.Fatalf("combined output or late failure lost: %s, %s", runs[0].Status, runs[0].Message)
	}
	if _, err := os.Stat(filepath.Join(dir, "recovered")); err != nil {
		t.Fatal(err)
	}
}

func TestScheduledAttackFailureAndPanicSkipRecovery(t *testing.T) {
	for _, tc := range []struct {
		name        string
		panicAttack bool
		wantMessage string
	}{
		{name: "error", wantMessage: "dial failed"},
		{name: "panic", panicAttack: true, wantMessage: "panicked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newRunTestServer(t)
			options := core.NewKafkaCommand()
			options.Action = core.KafkaFillAction
			options.Schedule, options.Duration = "@every 1h", "1ms"
			recovered := false
			attack := runTestAttack{
				attack: func(core.AttackConfig, Environment) error {
					time.Sleep(15 * time.Millisecond)
					if tc.panicAttack {
						panic("boom")
					}
					return errors.New("dial failed")
				},
				recover: func(core.Experiment, Environment) error {
					recovered = true
					return nil
				},
			}
			uid, err := server.ExecuteAttack(attack, options, core.CommandMode)
			if err != nil {
				t.Fatal(err)
			}
			server.Cron.Entries()[0].Job.Run()
			if recovered {
				t.Fatal("recovery executed with unpopulated template after failed attack")
			}
			runs, err := server.ExpRun.ListByExperimentUID(context.Background(), uid)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs: %v, %v", runs, err)
			}
			if runs[0].Status != core.RunFailed || runs[0].RecoverCommand != "" || !strings.Contains(runs[0].Message, tc.wantMessage) || strings.Contains(runs[0].Message, "invalid run recovery") {
				t.Fatalf("unexpected run state: %+v", runs[0])
			}
		})
	}
}

func TestScheduledRunRestoresHTTPConfigLogger(t *testing.T) {
	opt := core.NewHTTPAttackOption()
	opt.Action = core.HTTPRequestAction
	opt.URL = "http://127.0.0.1"
	opt.Count = 1
	config, err := opt.PreProcess()
	if err != nil {
		t.Fatal(err)
	}
	exp := &core.Experiment{Kind: config.AttackKind(), Action: config.String(), RecoverCommand: config.RecoverData()}
	var hasSink bool
	attack := runTestAttack{
		attack: func(cfg core.AttackConfig, _ Environment) error {
			httpCfg := cfg.(*core.HTTPAttackConfig)
			hasSink = httpCfg.Logger.GetSink() != nil
			httpCfg.Logger.Info("scheduled http attack")
			return nil
		},
		recover: func(core.Experiment, Environment) error { return nil },
	}
	factory := scheduledRunFuncs(attack, exp, Environment{})
	run := exp.NewRun()
	funcs, err := factory(run, func(data string) error { run.RecoverCommand = data; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := funcs.Attack(); err != nil {
		t.Fatal(err)
	}
	if !hasSink {
		t.Fatal("decoded HTTPAttackConfig lost its logger sink")
	}
}
