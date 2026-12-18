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
	"sync"

	cron "github.com/robfig/cron/v3"
)

type CronStore interface {
	Add(experimentID uint, cronEntryID cron.EntryID)
	Remove(experimentID uint) cron.EntryID
}

type cronStore struct {
	mu    sync.Mutex
	entry map[uint]cron.EntryID
}

func (cs *cronStore) Add(experimentID uint, cronEntryID cron.EntryID) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.entry[experimentID] = cronEntryID
}

func (cs *cronStore) Remove(experimentID uint) cron.EntryID {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	entryID := cs.entry[experimentID]
	delete(cs.entry, experimentID)
	return entryID
}
