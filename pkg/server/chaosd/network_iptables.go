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
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	"google.golang.org/protobuf/types/known/emptypb"
)

func (h *hostNetwork) iptables(ctx context.Context, args ...string) (string, error) {
	return h.run(ctx, "iptables", append([]string{"-w", "5"}, args...)...)
}

func (h *hostNetwork) resetChain(ctx context.Context, name string) error {
	out, err := h.iptables(ctx, "-N", name)
	if err != nil && !strings.Contains(out, "Chain already exists") {
		return err
	}
	_, err = h.iptables(ctx, "-F", name)
	return err
}

func (h *hostNetwork) SetIptablesChains(ctx context.Context, req *pb.IptablesChainsRequest) (*emptypb.Empty, error) {
	// Reset both entry chains even on empty replay to detach all previous rules,
	// including the CLASSIFY chains that SetTcs installs afterwards.
	for _, direction := range []string{"INPUT", "OUTPUT"} {
		name := "CHAOS-" + direction
		if err := h.resetChain(ctx, name); err != nil {
			return nil, err
		}
		rules, err := h.iptables(ctx, "-S", direction)
		if err != nil {
			return nil, err
		}
		jump := []string{"-A", direction, "-j", name}
		if !slices.Contains(strings.Split(rules, "\n"), strings.Join(jump, " ")) {
			if _, err := h.iptables(ctx, jump...); err != nil {
				return nil, err
			}
		}
	}
	for _, chain := range req.Chains {
		if err := h.setChain(ctx, chain); err != nil {
			return nil, err
		}
	}
	return &emptypb.Empty{}, nil
}

func (h *hostNetwork) setChain(ctx context.Context, chain *pb.Chain) error {
	var deviceFlag, match string
	switch chain.Direction {
	case pb.Chain_INPUT:
		deviceFlag, match = "-i", "src,dst"
	case pb.Chain_OUTPUT:
		deviceFlag, match = "-o", "dst,dst"
	default:
		return fmt.Errorf("unknown chain direction %d", chain.Direction)
	}
	if err := h.resetChain(ctx, chain.Name); err != nil {
		return err
	}

	sets := chain.Ipsets
	if len(sets) == 0 {
		sets = []string{""}
	}
	for _, set := range sets {
		args := []string{"-A", chain.Name, deviceFlag, cmp.Or(chain.Device, "eth0")}
		if set != "" {
			args = append(args, "-m", "set", "--match-set", set, match)
		}
		if chain.Protocol != "" {
			args = append(args, "--protocol", chain.Protocol)
			args = appendPorts(args, "--source-port", chain.SourcePorts)
			args = appendPorts(args, "--destination-port", chain.DestinationPorts)
			if chain.TcpFlags != "" {
				args = append(args, "--tcp-flags")
				args = append(args, strings.Fields(chain.TcpFlags)...)
			}
		}
		args = append(args, "-j")
		args = append(args, strings.Fields(chain.Target)...)
		if _, err := h.iptables(ctx, args...); err != nil {
			return err
		}
	}
	_, err := h.iptables(ctx, "-A", "CHAOS-"+chain.Direction.String(), "-j", chain.Name)
	return err
}

func appendPorts(args []string, flag, ports string) []string {
	if ports == "" {
		return args
	}
	if strings.Contains(ports, ",") {
		return append(args, "-m", "multiport", flag+"s", ports)
	}
	return append(args, flag, ports)
}
