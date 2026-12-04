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
	"sync"
	"testing"
	"time"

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

// recordingRunStore records the run status updates that a scheduled run writes.
type recordingRunStore struct {
	core.ExperimentRunStore

	lock     sync.Mutex
	statuses []string
}

func (s *recordingRunStore) NewRun(context.Context, *core.ExperimentRun) error {
	return nil
}

func (s *recordingRunStore) Update(_ context.Context, _ string, status string, _ string) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.statuses = append(s.statuses, status)
	return nil
}

func (s *recordingRunStore) recorded() []string {
	s.lock.Lock()
	defer s.lock.Unlock()
	return append([]string(nil), s.statuses...)
}

type stubExperimentStore struct {
	core.ExperimentStore
}

// newFailingAttackJob builds a scheduled job whose attack fails after applying
// part of the fault. The duration is long enough that the recovery timer cannot
// fire on its own during the test.
func newFailingAttackJob(attackErr error, recovered chan<- struct{}) (CronJob, *recordingRunStore) {
	runStore := &recordingRunStore{}
	scheduler := NewScheduler(runStore, &stubExperimentStore{})

	return CronJob{
		scheduler: &scheduler,
		experiment: &core.Experiment{
			ID:             1,
			Uid:            "test-uid",
			Kind:           core.NetworkAttack,
			Action:         "delay",
			RecoverCommand: `{"schedule":"@every 1h","duration":"1h","action":"delay","kind":"network"}`,
		},
		attackFunc: func() error {
			return attackErr
		},
		recoverFunc: func() error {
			recovered <- struct{}{}
			return nil
		},
	}, runStore
}

func TestCronJob_RunRecoversAfterFailedAttack(t *testing.T) {
	recovered := make(chan struct{}, 1)
	cj, runStore := newFailingAttackJob(errors.New("applied the ipset, tc rule failed"), recovered)

	cj.Run()

	select {
	case <-recovered:
	default:
		t.Error("recovery did not run after the attack failed, so a partially applied fault is left behind")
	}

	if got := runStore.recorded(); len(got) != 1 || got[0] != core.RunFailed {
		t.Errorf("run status: got %v, want [%s]", got, core.RunFailed)
	}

	if !cj.assertNoRecovery() {
		t.Error("job still reports a recovery in progress, so the next scheduled run would be skipped")
	}
}

func TestCronJob_RunDoesNotRecoverAfterSuccessfulAttack(t *testing.T) {
	recovered := make(chan struct{}, 1)
	cj, runStore := newFailingAttackJob(nil, recovered)

	cj.Run()

	select {
	case <-recovered:
		t.Error("recovery ran immediately after a successful attack instead of waiting for the duration")
	default:
	}

	if got := runStore.recorded(); len(got) != 1 || got[0] != core.RunSuccess {
		t.Errorf("run status: got %v, want [%s]", got, core.RunSuccess)
	}
}
