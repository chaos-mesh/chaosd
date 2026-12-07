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
	scheduler   *Scheduler
	experiment  *core.Experiment
	attackFunc  func() error
	recoverFunc func() error
	prepareRun  func(*core.ExperimentRun, func(string) error) (RunFuncs, error)

	// mutable fields protected by sync.Locker
	waitForRecovery bool
	lock            sync.Mutex
}

func hasCronDurationExceeded(startedAt time.Time, duration time.Duration) bool {
	return time.Until(startedAt.Add(duration)).Milliseconds() < 0
}

func (cj *CronJob) RecoverRun(expRun *core.ExperimentRun) {
	defer cj.setWaitForRecovery(false)
	log.Info("recovering attack on exp run", zap.String("expRunUID", expRun.UID))
	if err := cj.recoverFunc(); err != nil {
		log.Warn("recovery failed", zap.Error(err))
	} else {
		if err := cj.scheduler.expRunStore.Update(context.Background(), expRun.UID, core.RunRecovered, ""); err != nil {
			log.Error("failed to update in DB", zap.Error(err))
		}
	}
}

func (cj *CronJob) assertNoRecovery() bool {
	cj.lock.Lock()
	waitingForRecovery := cj.waitForRecovery
	cj.lock.Unlock()
	return !waitingForRecovery
}

func (cj *CronJob) setWaitForRecovery(waitForRecovery bool) {
	cj.lock.Lock()
	cj.waitForRecovery = waitForRecovery
	cj.lock.Unlock()
}

// Run implements cron.Job interface, used when scheduling cron jobs
func (cj *CronJob) Run() {
	if cj.prepareRun != nil {
		cj.runWithSnapshot()
		return
	}
	if !cj.assertNoRecovery() {
		log.Info("skipping scheduled execution of attack since recovery in progress", zap.String("expId", cj.experiment.Uid))
		return
	}

	var newRun *core.ExperimentRun
	var recoverTimer *time.Timer
	defer func() {
		var updErr error
		if panicRec := recover(); panicRec != nil {
			var panicErr error
			if panicErr, _ = panicRec.(error); panicErr == nil {
				panicErr = perr.New(panicRec.(string))
			}
			log.Error("scheduled run errored", zap.String("expId", cj.experiment.Uid), zap.Error(panicErr))
			if newRun != nil {
				updErr = cj.scheduler.expRunStore.Update(context.Background(), newRun.UID, core.RunFailed, panicErr.Error())
				if recoverTimer != nil {
					cj.setWaitForRecovery(false)
					recoverTimer.Stop()
				}
			} else {
				// cannot even create a new run, maybe due to config error
				// so better to set ERROR on the experiment and remove from scheduler
				_ = cj.scheduler.Remove(cj.experiment.ID)
				updErr = cj.scheduler.expStore.Update(context.Background(), cj.experiment.Uid, core.Error, "", cj.experiment.RecoverCommand)
			}
		} else {
			log.Info("scheduled run success", zap.String("expId", cj.experiment.Uid))
			if newRun != nil {
				updErr = cj.scheduler.expRunStore.Update(context.Background(), newRun.UID, core.RunSuccess, "")
			}
		}
		if updErr != nil {
			log.Error("failed to update in DB", zap.Error(updErr))
		}
	}()

	log.Info("Started new run", zap.String("expId", cj.experiment.Uid))
	cfg, err := cj.experiment.GetRequestCommand()
	if err != nil {
		panic(perr.WithStack(err))
	}
	cronDuration, err := cfg.ScheduleDuration()
	if err != nil {
		panic(perr.WithStack(err))
	}

	newRun = cj.experiment.NewRun()
	if err = cj.scheduler.expRunStore.NewRun(context.Background(), newRun); err != nil {
		panic(perr.WithStack(err))
	}

	if cronDuration != nil {
		cj.setWaitForRecovery(true)
		recoverTimer = time.AfterFunc(*cronDuration, func() {
			cj.RecoverRun(newRun)
		})
	}

	log.Info("executing attack on new exp run", zap.String("expRunUID", newRun.UID))
	if err = cj.attackFunc(); err != nil {
		panic(perr.WithMessage(err, "attack failed"))
	}
}

type RunFuncs struct {
	Attack  func() error
	Recover func() error
}

type scheduledRun struct {
	run           *core.ExperimentRun
	store         core.ExperimentRunStore
	recoveryStore core.RunRecoveryStore
	kind          string
	action        string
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
		r.snapshotErr = runSafely(func() error {
			config, err := core.DecodeAttackConfig(r.kind, data)
			if err != nil {
				return perr.Wrap(err, "invalid run recovery command")
			}
			if config.String() != r.action {
				return perr.New("run recovery command action does not match experiment")
			}
			r.run.RecoverCommand = data
			return r.recoveryStore.SaveRecovery(context.Background(), r.run.UID, data)
		})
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

func (cj *CronJob) runWithSnapshot() {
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
		run: cj.experiment.NewRun(), store: cj.scheduler.expRunStore,
		recoveryStore: cj.scheduler.expRunStore.(core.RunRecoveryStore),
		kind:          cj.experiment.Kind, action: cj.experiment.Action, ready: make(chan struct{}),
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

func (scheduler *Scheduler) Schedule(
	exp *core.Experiment, spec string, attackFunc func() error, recoverFunc func() error) error {
	cj := CronJob{
		scheduler:   scheduler,
		experiment:  exp,
		attackFunc:  attackFunc,
		recoverFunc: recoverFunc,
	}
	entryID, err := scheduler.AddJob(spec, &cj)
	if err != nil {
		return err
	}
	scheduler.cronStore.Add(exp.ID, entryID)
	defer func() {
		log.Info("Scheduled new attack cron", zap.String("expUid", exp.Uid), zap.String("cron", spec))
	}()
	return nil
}

// ScheduleRuns binds a fresh attack and recovery pair to each persisted run.
func (scheduler *Scheduler) ScheduleRuns(exp *core.Experiment, spec string,
	prepare func(*core.ExperimentRun, func(string) error) (RunFuncs, error)) error {
	if _, ok := scheduler.expRunStore.(core.RunRecoveryStore); !ok {
		return perr.New("experiment run store does not support recovery snapshots")
	}
	if exp == nil {
		return perr.New("scheduled experiment is nil")
	}
	if prepare == nil {
		return perr.New("scheduled run factory is nil")
	}
	config, err := core.DecodeAttackConfig(exp.Kind, exp.RecoverCommand)
	if err != nil {
		return perr.Wrap(err, "invalid scheduled experiment")
	}
	if config.String() != exp.Action {
		return perr.New("scheduled experiment action does not match recovery command")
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
