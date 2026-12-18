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

// Package scheduler manages in-memory cron jobs and recovery timers that do not survive a restart.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/go-logr/zapr"
	"github.com/pingcap/log"
	perr "github.com/pkg/errors"
	cron "github.com/robfig/cron/v3"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type Scheduler struct {
	*cron.Cron
	expStore    core.ExperimentStore
	expRunStore core.ExperimentRunStore
	cronStore   CronStore
}

type CronJob struct {
	// immutable fields
	scheduler  *Scheduler
	experiment *core.Experiment
	prepareRun func(*core.ExperimentRun, func(string) error) (RunFuncs, error)

	// mutable fields protected by lock
	waitForRecovery bool
	lock            sync.Mutex
}

func (cj *CronJob) setWaitForRecovery(waitForRecovery bool) {
	cj.lock.Lock()
	cj.waitForRecovery = waitForRecovery
	cj.lock.Unlock()
}

type RunFuncs struct {
	Attack  func() error
	Recover func() error
}

type scheduledRun struct {
	run           *core.ExperimentRun
	store         core.ExperimentRunStore
	recoveryStore core.RunRecoveryStore
	ready         chan struct{}
	publishOnce   sync.Once
	snapshotErr   error
}

func runSafely(fn func() error) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = fmt.Errorf("scheduled run panicked: %v", value)
		}
	}()
	return fn()
}

func (r *scheduledRun) publish(data string) error {
	r.publishOnce.Do(func() {
		defer close(r.ready)
		if data == "" {
			return
		}
		r.run.RecoverCommand = data
		r.snapshotErr = r.recoveryStore.SaveRecovery(context.Background(), r.run.UID, data)
	})
	return r.snapshotErr
}

func (r *scheduledRun) closeReady() {
	r.publishOnce.Do(func() {
		close(r.ready)
	})
}

func (r *scheduledRun) record(status string, err error) {
	failure := errors.Join(err, r.snapshotErr)
	if failure != nil {
		status = core.RunFailed
		r.run.Message = failure.Error()
	}
	r.run.Status = status
	if err := r.store.Update(context.Background(), r.run.UID, status, r.run.Message); err != nil {
		failure = errors.Join(failure, err)
		r.run.Status = core.RunFailed
		r.run.Message = failure.Error()
		log.Error("failed to update experiment run", zap.String("expRunUID", r.run.UID), zap.Error(err))
	}
	if failure != nil {
		log.Error("scheduled run failed", zap.String("expRunUID", r.run.UID), zap.Error(failure))
	}
}

// Run implements cron.Job interface, used when scheduling cron jobs.
func (cj *CronJob) Run() {
	cj.lock.Lock()
	if cj.waitForRecovery {
		cj.lock.Unlock()
		return
	}
	cj.waitForRecovery = true
	cj.lock.Unlock()
	defer cj.setWaitForRecovery(false)

	config, err := core.DecodeAttackConfig(cj.experiment.Kind, cj.experiment.RecoverCommand)
	if err != nil {
		log.Error("invalid scheduled experiment", zap.Error(err))
		return
	}
	duration, err := config.ScheduleDuration()
	if err != nil {
		log.Error("invalid scheduled duration", zap.Error(err))
		return
	}
	r := &scheduledRun{
		run:           cj.experiment.NewRun(),
		store:         cj.scheduler.expRunStore,
		recoveryStore: cj.scheduler.expRunStore.(core.RunRecoveryStore),
		ready:         make(chan struct{}),
	}
	if err := r.store.NewRun(context.Background(), r.run); err != nil {
		log.Error("failed to create experiment run", zap.Error(err))
		return
	}
	var funcs RunFuncs
	if err := runSafely(func() error {
		var err error
		funcs, err = cj.prepareRun(r.run, r.publish)
		return err
	}); err != nil {
		r.record(core.RunFailed, err)
		return
	}

	var timer *time.Timer
	var recoveryErr error
	recoveryDone := make(chan struct{})
	if duration != nil {
		timer = time.AfterFunc(*duration, func() {
			defer close(recoveryDone)
			<-r.ready
			if r.run.RecoverCommand == "" {
				return
			}
			recoveryErr = runSafely(funcs.Recover)
		})
	}
	attackErr := runSafely(funcs.Attack)
	if attackErr != nil {
		r.closeReady()
	} else {
		_ = r.publish("")
	}
	status := core.RunSuccess
	if timer != nil && (attackErr == nil || !timer.Stop()) {
		<-recoveryDone
		status = core.RunRecovered
	}
	r.record(status, errors.Join(attackErr, recoveryErr))
}

func NewScheduler(expRunStore core.ExperimentRunStore, expStore core.ExperimentStore) Scheduler {
	return Scheduler{
		Cron: cron.New(
			cron.WithLocation(time.UTC),
			cron.WithChain(cron.SkipIfStillRunning(cron.DiscardLogger)),
			cron.WithLogger(zapr.NewLogger(log.L())),
		),
		expRunStore: expRunStore,
		expStore:    expStore,
		cronStore:   &cronStore{entry: make(map[uint]cron.EntryID)},
	}
}

// ScheduleRuns binds a fresh attack and recovery pair to each persisted run.
func (scheduler *Scheduler) ScheduleRuns(exp *core.Experiment, spec string,
	prepare func(*core.ExperimentRun, func(string) error) (RunFuncs, error)) error {
	if _, ok := scheduler.expRunStore.(core.RunRecoveryStore); !ok {
		return perr.New("experiment run store does not support recovery snapshots")
	}
	if exp == nil || prepare == nil {
		return perr.New("scheduled experiment and run factory are required")
	}
	config, err := core.DecodeAttackConfig(exp.Kind, exp.RecoverCommand)
	if err != nil {
		return perr.Wrap(err, "invalid scheduled experiment")
	}
	if _, err := config.ScheduleDuration(); err != nil {
		return perr.Wrap(err, "invalid scheduled duration")
	}
	cj := &CronJob{scheduler: scheduler, experiment: exp, prepareRun: prepare}
	entryID, err := scheduler.AddJob(spec, cj)
	if err != nil {
		return err
	}
	scheduler.cronStore.Add(exp.ID, entryID)
	return nil
}

// Remove cancels future invocations registered in this scheduler instance.
// It does not stop an active run or its recovery timer.
func (scheduler Scheduler) Remove(expID uint) error {
	scheduler.Cron.Remove(scheduler.cronStore.Remove(expID))
	return nil
}

func (scheduler Scheduler) Start() {
	log.Info("Starting Scheduler")
	scheduler.Cron.Start()
}
