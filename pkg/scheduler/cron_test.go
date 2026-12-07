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

package scheduler

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	cron "github.com/robfig/cron/v3"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestScheduler_CronDurationExceeded(t *testing.T) {
	diffDuration, _ := time.ParseDuration("30s")
	startedAt := time.Now().Add(-diffDuration)
	log.Println(startedAt)
	for _, test := range []struct {
		name     string
		duration time.Duration
		want     bool
	}{
		{
			name:     "not exceeded",
			duration: diffDuration * 2,
			want:     false,
		},
		{
			name:     "exceeded",
			duration: diffDuration / 2,
			want:     true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := hasCronDurationExceeded(startedAt, test.duration)
			if got != test.want {
				t.Errorf("wrong result. got: %v, want: %v", got, test.want)
			}
		})
	}
}

type runStore struct {
	core.ExperimentRunStore
	mu              sync.Mutex
	runs            []core.ExperimentRun
	saveErr         error
	updateErr       error
	updateErrStatus string
}

func (s *runStore) NewRun(_ context.Context, run *core.ExperimentRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, *run)
	return nil
}

func (s *runStore) SaveRecovery(_ context.Context, uid, command string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	for i := range s.runs {
		if s.runs[i].UID == uid {
			s.runs[i].RecoverCommand = command
			return nil
		}
	}
	return errors.New("run missing")
}

func (s *runStore) Update(_ context.Context, uid, status, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updateErr != nil && (s.updateErrStatus == "" || s.updateErrStatus == status) {
		err := s.updateErr
		s.updateErr = nil
		return err
	}
	for i := range s.runs {
		if s.runs[i].UID == uid {
			s.runs[i].Status, s.runs[i].Message = status, message
			return nil
		}
	}
	return errors.New("run missing")
}

func (s *runStore) last() (core.ExperimentRun, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs[len(s.runs)-1], len(s.runs)
}

const recoveryJSON = `{"kind":"stress","action":"cpu","stress-ng-pid":23}`

func newSnapshotJob(t *testing.T, store *runStore, duration string,
	prepare func(*core.ExperimentRun, func(string) error) (RunFuncs, error)) cron.Job {
	t.Helper()
	config := core.NewStressCommand()
	config.Action, config.Duration = core.StressCPUAction, duration
	exp := &core.Experiment{Kind: config.AttackKind(), Action: config.String(), RecoverCommand: config.RecoverData()}
	scheduler := NewScheduler(store, nil)
	if err := scheduler.ScheduleRuns(exp, "@every 1h", prepare); err != nil {
		t.Fatal(err)
	}
	return scheduler.Entries()[0].Job
}

func waitRun(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduled run did not finish")
	}
}

func TestScheduledRunSnapshotFailures(t *testing.T) {
	for _, tc := range []struct {
		name, data, duration, message             string
		attackErr, recoverErr, saveErr, updateErr error
		skipPublish, panicAttack, wantRecovery    bool
	}{
		{name: "empty", message: "invalid run recovery"},
		{name: "null", data: "null", message: "invalid run recovery"},
		{name: "empty-object", data: "{}", message: "kind"},
		{name: "broken-json", data: "{", message: "invalid run recovery"},
		{name: "invalid-field", data: `{"kind":"stress","action":"cpu","stress-ng-pid":"bad"}`, message: "invalid run recovery"},
		{name: "wrong-action", data: `{"kind":"stress","action":"mem"}`, message: "action"},
		{name: "save", data: recoveryJSON, saveErr: errors.New("save failed"), message: "save failed", wantRecovery: true},
		{name: "recover", data: recoveryJSON, recoverErr: errors.New("recover failed"), message: "recover failed", wantRecovery: true},
		{name: "status", data: recoveryJSON, updateErr: errors.New("status failed"), message: "status failed", wantRecovery: true},
		{name: "attack", data: recoveryJSON, duration: "1h", attackErr: errors.New("attack failed"), message: "attack failed"},
		{name: "attack-before-publish", skipPublish: true, attackErr: errors.New("attack failed"), message: "attack failed"},
		{name: "panic", skipPublish: true, panicAttack: true, message: "panicked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &runStore{saveErr: tc.saveErr, updateErr: tc.updateErr}
			duration := tc.duration
			if duration == "" {
				duration = "1ms"
			}
			recovered := false
			job := newSnapshotJob(t, store, duration, func(run *core.ExperimentRun, publish func(string) error) (RunFuncs, error) {
				return RunFuncs{
					Attack: func() error {
						if tc.skipPublish {
							time.Sleep(10 * time.Millisecond)
						}
						if tc.panicAttack {
							panic(42)
						}
						if !tc.skipPublish {
							_ = publish(tc.data)
						}
						return tc.attackErr
					},
					Recover: func() error {
						recovered = true
						if run.RecoverCommand != recoveryJSON {
							t.Error("recovery did not use this run's in-memory snapshot")
						}
						return tc.recoverErr
					},
				}, nil
			})
			done := make(chan struct{})
			go func() { job.Run(); close(done) }()
			waitRun(t, done)
			run, _ := store.last()
			wantStatus := core.RunFailed
			if tc.updateErr != nil {
				wantStatus = core.RunStarted
			}
			if recovered != tc.wantRecovery || run.Status != wantStatus || (tc.updateErr == nil && !strings.Contains(run.Message, tc.message)) {
				t.Fatalf("recovered=%v, status=%s, message=%s", recovered, run.Status, run.Message)
			}
			if tc.skipPublish && strings.Contains(run.Message, "invalid run recovery") {
				t.Fatalf("unpublished failure recorded spurious snapshot error: %s", run.Message)
			}
			if tc.data == recoveryJSON && tc.saveErr == nil && run.RecoverCommand != recoveryJSON {
				t.Fatal("failure discarded captured recovery data")
			}
		})
	}
}

func TestScheduledRunWaitsForSnapshot(t *testing.T) {
	store := &runStore{}
	started, release, recovered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	job := newSnapshotJob(t, store, "1ms", func(_ *core.ExperimentRun, publish func(string) error) (RunFuncs, error) {
		return RunFuncs{
			Attack:  func() error { close(started); <-release; return publish(recoveryJSON) },
			Recover: func() error { close(recovered); return nil },
		}, nil
	})
	done := make(chan struct{})
	go func() { job.Run(); close(done) }()
	waitRun(t, started)
	select {
	case <-recovered:
		t.Error("recovered before this run published its snapshot")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	waitRun(t, done)
	run, _ := store.last()
	if run.Status != core.RunRecovered {
		t.Fatalf("status = %s", run.Status)
	}
}

func TestScheduledRunEarlyRecoveryKeepsStatusAndSlot(t *testing.T) {
	for _, tc := range []struct {
		name                string
		lateErr, recoverErr error
		updateErr           error
	}{
		{name: "success"},
		{name: "late-attack-failure", lateErr: errors.New("late attack failure")},
		{name: "recovery-failure", recoverErr: errors.New("recovery failed")},
		{name: "late-attack-failure-write-fails", lateErr: errors.New("late attack failure"), updateErr: errors.New("status failed")},
		{name: "recovery-failure-write-fails", recoverErr: errors.New("recovery failed"), updateErr: errors.New("status failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &runStore{updateErr: tc.updateErr, updateErrStatus: core.RunFailed}
			recovered, releaseAttack := make(chan struct{}), make(chan struct{})
			job := newSnapshotJob(t, store, "1ms", func(_ *core.ExperimentRun, publish func(string) error) (RunFuncs, error) {
				return RunFuncs{
					Attack: func() error {
						_ = publish(recoveryJSON)
						<-releaseAttack
						_ = publish(`{"kind":"stress","action":"cpu","stress-ng-pid":99}`)
						return tc.lateErr
					},
					Recover: func() error { close(recovered); return tc.recoverErr },
				}, nil
			})
			done := make(chan struct{})
			go func() { job.Run(); close(done) }()
			waitRun(t, recovered)
			job.Run()
			if _, count := store.last(); count != 1 {
				t.Error("next run started while the previous attack was still returning")
			}
			close(releaseAttack)
			waitRun(t, done)
			run, _ := store.last()
			want := core.RunRecovered
			if tc.lateErr != nil || tc.recoverErr != nil {
				want = core.RunFailed
			}
			if tc.updateErr != nil {
				want = core.RunStarted
			}
			if run.Status != want || (tc.updateErr == nil && tc.lateErr != nil && !strings.Contains(run.Message, tc.lateErr.Error())) ||
				(tc.updateErr == nil && tc.recoverErr != nil && !strings.Contains(run.Message, tc.recoverErr.Error())) {
				t.Fatalf("late attack overwrote state: %s, %s", run.Status, run.Message)
			}
			if run.RecoverCommand != recoveryJSON {
				t.Fatal("second publication replaced the recovery snapshot")
			}
		})
	}
}

func TestScheduleRetainsLegacyStoreCompatibility(t *testing.T) {
	store := &runStore{}
	legacy := struct{ core.ExperimentRunStore }{store}
	scheduler := NewScheduler(legacy, nil)
	config := core.NewStressCommand()
	config.Action = core.StressCPUAction
	exp := &core.Experiment{Kind: config.AttackKind(), RecoverCommand: config.RecoverData()}
	if err := scheduler.ScheduleRuns(exp, "@every 1h", func(*core.ExperimentRun, func(string) error) (RunFuncs, error) {
		return RunFuncs{}, nil
	}); err == nil {
		t.Fatal("snapshot schedule accepted a store without snapshot support")
	}
	attacked := false
	if err := scheduler.Schedule(exp, "@every 1h", func() error { attacked = true; return nil }, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	scheduler.Entries()[0].Job.Run()
	if !attacked {
		t.Fatal("legacy schedule did not execute")
	}
}

func TestScheduleRunsRejectsInvalidConfiguration(t *testing.T) {
	valid := core.NewStressCommand()
	valid.Action, valid.Duration = core.StressCPUAction, "1ms"
	validExp := &core.Experiment{Kind: valid.AttackKind(), Action: valid.String(), RecoverCommand: valid.RecoverData()}
	noop := func(*core.ExperimentRun, func(string) error) (RunFuncs, error) { return RunFuncs{}, nil }

	for _, tc := range []struct {
		name    string
		exp     *core.Experiment
		prepare func(*core.ExperimentRun, func(string) error) (RunFuncs, error)
	}{
		{name: "nil-experiment", prepare: noop},
		{name: "nil-factory", exp: validExp},
		{name: "invalid-json", exp: &core.Experiment{Kind: core.StressAttack, Action: core.StressCPUAction, RecoverCommand: "{"}, prepare: noop},
		{name: "mismatched-action", exp: &core.Experiment{Kind: core.StressAttack, Action: core.StressMemAction, RecoverCommand: valid.RecoverData()}, prepare: noop},
		{name: "invalid-duration", exp: &core.Experiment{Kind: core.StressAttack, Action: core.StressCPUAction, RecoverCommand: `{"kind":"stress","action":"cpu","duration":"not-a-duration"}`}, prepare: noop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheduler := NewScheduler(&runStore{}, nil)
			if err := scheduler.ScheduleRuns(tc.exp, "@every 1h", tc.prepare); err == nil {
				t.Fatalf("ScheduleRuns accepted invalid case %q", tc.name)
			}
			if len(scheduler.Entries()) != 0 {
				t.Fatalf("invalid schedule registered %d entries", len(scheduler.Entries()))
			}
		})
	}
}
