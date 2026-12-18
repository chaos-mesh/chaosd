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
	"path/filepath"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon"
	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"

	"github.com/chaos-mesh/chaosd/pkg/config"
	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/scheduler"
	"github.com/chaos-mesh/chaosd/pkg/utils"
)

type Server struct {
	ruleLockPath string
	expStore     core.ExperimentStore
	ExpRun       core.ExperimentRunStore
	Cron         scheduler.Scheduler
	ipsetRule    core.IPSetRuleStore
	iptablesRule core.IptablesRuleStore
	tcRule       core.TCRuleStore
	conf         *config.Config
	svr          pb.ChaosDaemonServer

	CmdPools map[string]*utils.CommandPools
}

func NewServer(
	conf *config.Config,
	exp core.ExperimentStore,
	expRun core.ExperimentRunStore,
	ipset core.IPSetRuleStore,
	iptables core.IptablesRuleStore,
	tc core.TCRuleStore,
	svr *chaosdaemon.DaemonServer,
	cron scheduler.Scheduler,
) *Server {
	return &Server{
		ruleLockPath: filepath.Join(utils.GetProgramPath(), "chaosd.network.lock"),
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
