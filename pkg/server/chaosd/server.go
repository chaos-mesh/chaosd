// Copyright 2020 Chaos Mesh Authors.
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
	"sync"

	"github.com/chaos-mesh/chaosd/pkg/config"
	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/scheduler"
	"github.com/chaos-mesh/chaosd/pkg/utils"
)

type Server struct {
	networkMu    sync.Mutex
	expStore     core.ExperimentStore
	ExpRun       core.ExperimentRunStore
	Cron         scheduler.Scheduler
	ipsetRule    core.IPSetRuleStore
	iptablesRule core.IptablesRuleStore
	tcRule       core.TCRuleStore
	conf         *config.Config
	svr          NetworkDaemon

	cmdPoolsMu sync.Mutex
	CmdPools   map[string]*utils.CommandPools

	nicDown nicDownHelpers
}

func (s *Server) setCmdPool(uid string, pool *utils.CommandPools) {
	s.cmdPoolsMu.Lock()
	defer s.cmdPoolsMu.Unlock()
	if s.CmdPools == nil {
		s.CmdPools = make(map[string]*utils.CommandPools)
	}
	s.CmdPools[uid] = pool
}

func (s *Server) getCmdPool(uid string) *utils.CommandPools {
	s.cmdPoolsMu.Lock()
	defer s.cmdPoolsMu.Unlock()
	return s.CmdPools[uid]
}

func (s *Server) takeCmdPool(uid string) (*utils.CommandPools, bool) {
	s.cmdPoolsMu.Lock()
	defer s.cmdPoolsMu.Unlock()
	pool, ok := s.CmdPools[uid]
	if ok {
		delete(s.CmdPools, uid)
	}
	return pool, ok
}

func (s *Server) removeCmdPool(uid string, pool *utils.CommandPools) {
	s.cmdPoolsMu.Lock()
	defer s.cmdPoolsMu.Unlock()
	if s.CmdPools[uid] == pool {
		delete(s.CmdPools, uid)
	}
}

func NewServer(
	conf *config.Config,
	exp core.ExperimentStore,
	expRun core.ExperimentRunStore,
	ipset core.IPSetRuleStore,
	iptables core.IptablesRuleStore,
	tc core.TCRuleStore,
	svr NetworkDaemon,
	cron scheduler.Scheduler,
) *Server {
	return &Server{
		conf:         conf,
		expStore:     exp,
		Cron:         cron,
		ExpRun:       expRun,
		ipsetRule:    ipset,
		iptablesRule: iptables,
		tcRule:       tc,
		svr:          svr,
		CmdPools:     make(map[string]*utils.CommandPools),
	}
}
