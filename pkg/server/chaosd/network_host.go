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
	"fmt"
	"net"
	"os/exec"
	"strings"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type NetworkDaemon interface {
	FlushIPSets(context.Context, *pb.IPSetsRequest) (*emptypb.Empty, error)
	SetIptablesChains(context.Context, *pb.IptablesChainsRequest) (*emptypb.Empty, error)
	SetTcs(context.Context, *pb.TcsRequest) (*emptypb.Empty, error)
	SetDNSServer(context.Context, *pb.SetDNSServerRequest) (*emptypb.Empty, error)
}

type hostNetwork struct {
	run        func(context.Context, string, ...string) (string, error)
	interfaces func() ([]net.Interface, error)
	resolvConf string
}

func NewHostNetwork() NetworkDaemon {
	return &hostNetwork{
		run:        runNetworkCommand,
		interfaces: net.Interfaces,
		resolvConf: "/etc/resolv.conf",
	}
}

func runNetworkCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", cmd.String(), err, strings.TrimSpace(string(out)))
	}
	return string(out), err
}

func (h *hostNetwork) FlushIPSets(ctx context.Context, req *pb.IPSetsRequest) (*emptypb.Empty, error) {
	for _, set := range req.Ipsets {
		if err := h.replaceIPSet(ctx, set); err != nil {
			return nil, err
		}
	}
	return &emptypb.Empty{}, nil
}

func (h *hostNetwork) replaceIPSet(ctx context.Context, set *pb.IPSet) error {
	if set.Type != core.NetIPSet {
		return fmt.Errorf("unexpected IP set type: %s", set.Type)
	}

	// Populate a temporary set first. Rules can keep referencing the live set.
	tmp := set.Name + "old"
	out, err := h.run(ctx, "ipset", "create", tmp, core.NetIPSet)
	if err != nil {
		if !strings.Contains(out, "set with the same name already exists") {
			return err
		}
		if _, err := h.run(ctx, "ipset", "flush", tmp); err != nil {
			return err
		}
	}
	for _, cidr := range set.Cidrs {
		if _, err := h.run(ctx, "ipset", "add", tmp, cidr, "-exist"); err != nil {
			return err
		}
	}
	out, err = h.run(ctx, "ipset", "rename", tmp, set.Name)
	if err == nil || !strings.Contains(out, "a set with the new name already exists") {
		return err
	}
	if _, err := h.run(ctx, "ipset", "swap", tmp, set.Name); err != nil {
		return err
	}
	_, err = h.run(ctx, "ipset", "destroy", tmp)
	return err
}
