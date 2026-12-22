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
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	"google.golang.org/protobuf/types/known/emptypb"
)

type tcFilter struct {
	ipset, protocol, sourcePort, egressPort string
}

func filterForTC(tc *pb.Tc) tcFilter {
	return tcFilter{tc.Ipset, tc.Protocol, tc.SourcePort, tc.EgressPort}
}

func (h *hostNetwork) SetTcs(ctx context.Context, req *pb.TcsRequest) (*emptypb.Empty, error) {
	interfaces, err := h.interfaces()
	if err != nil {
		return nil, err
	}
	var flushErr error
	for _, iface := range interfaces {
		out, err := h.run(ctx, "tc", "qdisc", "del", "dev", iface.Name, "root")
		if err == nil || strings.Contains(out, "Cannot delete qdisc with handle of zero.") ||
			strings.Contains(out, "RTNETLINK answers: No such file or directory") {
			continue
		}
		if flushErr == nil {
			flushErr = err
		}
	}
	if flushErr != nil {
		return nil, flushErr
	}

	devices := make(map[string][]*pb.Tc)
	for _, tc := range req.Tcs {
		device := cmp.Or(tc.Device, "eth0")
		devices[device] = append(devices[device], tc)
	}
	for device, rules := range devices {
		if err := h.setDeviceTCs(ctx, device, rules); err != nil {
			return nil, err
		}
	}
	return &emptypb.Empty{}, nil
}

func (h *hostNetwork) setDeviceTCs(ctx context.Context, device string, rules []*pb.Tc) error {
	// Chain global qdiscs first, then give each distinct filter a band in
	// first-seen order. Rules with the same filter share that band's chain.
	groups := make(map[tcFilter][]*pb.Tc)
	var filters []tcFilter
	parent := ""
	handle := 0
	for _, tc := range rules {
		filter := filterForTC(tc)
		if filter != (tcFilter{}) {
			if _, ok := groups[filter]; !ok {
				filters = append(filters, filter)
			}
			groups[filter] = append(groups[filter], tc)
			continue
		}
		handle++
		if err := h.addTC(ctx, device, parent, handle, tc); err != nil {
			return err
		}
		parent = fmt.Sprintf("%d:", handle)
	}
	if len(filters) == 0 {
		return nil
	}

	prio := handle + 1
	// Keep the first three bands for ordinary traffic.
	if err := h.addQdisc(ctx, device, parent, prio, "prio", "bands", strconv.Itoa(3+len(filters)),
		"priomap", "1", "2", "2", "2", "1", "2", "0", "0", "1", "1", "1", "1", "1", "1", "1", "1"); err != nil {
		return err
	}
	for band := 1; band <= 3; band++ {
		if err := h.addQdisc(ctx, device, fmt.Sprintf("%d:%d", prio, band), prio+band, "sfq"); err != nil {
			return err
		}
	}

	handle = prio + 3
	for i, filter := range filters {
		class := fmt.Sprintf("%d:%d", prio, i+4)
		parent = class
		for _, tc := range groups[filter] {
			handle++
			if err := h.addTC(ctx, device, parent, handle, tc); err != nil {
				return err
			}
			parent = fmt.Sprintf("%d:", handle)
		}
		chain := &pb.Chain{
			Name:             fmt.Sprintf("TC-TABLES-%d", i),
			Direction:        pb.Chain_OUTPUT,
			Target:           "CLASSIFY --set-class " + class,
			Device:           device,
			Protocol:         filter.protocol,
			SourcePorts:      filter.sourcePort,
			DestinationPorts: filter.egressPort,
		}
		if filter.ipset != "" {
			chain.Ipsets = []string{filter.ipset}
		}
		if err := h.setChain(ctx, chain); err != nil {
			return err
		}
	}
	return nil
}

func (h *hostNetwork) addQdisc(ctx context.Context, device, parent string, handle int, params ...string) error {
	args := []string{"qdisc", "add", "dev", device}
	if parent == "" {
		args = append(args, "root")
	} else {
		args = append(args, "parent", parent)
	}
	args = append(args, "handle", fmt.Sprintf("%d:", handle))
	_, err := h.run(ctx, "tc", append(args, params...)...)
	return err
}

func (h *hostNetwork) addTC(ctx context.Context, device, parent string, handle int, tc *pb.Tc) error {
	switch tc.Type {
	case pb.Tc_NETEM:
		if tc.Netem == nil {
			return errors.New("missing netem parameters")
		}
		args, err := netemArgs(tc.Netem)
		if err != nil {
			return err
		}
		return h.addQdisc(ctx, device, parent, handle, args...)
	case pb.Tc_BANDWIDTH:
		tbf := tc.Tbf
		if tbf == nil {
			return errors.New("missing tbf parameters")
		}
		args := []string{"tbf", "rate", tbf.Rate, "burst", fmt.Sprint(tbf.Buffer)}
		if tbf.Limit > 0 {
			args = append(args, "limit", fmt.Sprint(tbf.Limit))
		}
		if tbf.PeakRate > 0 {
			args = append(args, "peakrate", fmt.Sprint(tbf.PeakRate), "mtu", fmt.Sprint(tbf.MinBurst))
		}
		return h.addQdisc(ctx, device, parent, handle, args...)
	default:
		return fmt.Errorf("unknown tc qdisc type %d", tc.Type)
	}
}

// tc accepts s, ms and us. Round fractional microseconds up to avoid losing a delay.
func tcDuration(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return "", err
	}
	switch {
	case d < 0:
		return "", fmt.Errorf("negative duration %s", value)
	case d == 0:
		return "", nil
	case d%time.Second == 0:
		return fmt.Sprintf("%ds", d/time.Second), nil
	case d%time.Millisecond == 0:
		return fmt.Sprintf("%dms", d/time.Millisecond), nil
	default:
		return fmt.Sprintf("%dus", (d-1)/time.Microsecond+1), nil
	}
}

func netemArgs(n *pb.Netem) ([]string, error) {
	delay, err := tcDuration(n.Time)
	if err != nil {
		return nil, fmt.Errorf("netem delay: %w", err)
	}
	jitter, err := tcDuration(n.Jitter)
	if err != nil {
		return nil, fmt.Errorf("netem jitter: %w", err)
	}
	args := []string{"netem"}
	if delay != "" {
		args = append(args, "delay", delay)
		if jitter != "" {
			args = append(args, jitter)
			if n.DelayCorr > 0 {
				args = append(args, fmt.Sprintf("%f", n.DelayCorr))
			}
		}
		if n.Reorder > 0 {
			args = appendProbability(args, "reorder", n.Reorder, n.ReorderCorr)
			if n.Gap > 0 {
				args = append(args, "gap", fmt.Sprint(n.Gap))
			}
		}
	}
	if n.Limit > 0 {
		args = append(args, "limit", fmt.Sprint(n.Limit))
	}
	args = appendProbability(args, "loss", n.Loss, n.LossCorr)
	args = appendProbability(args, "duplicate", n.Duplicate, n.DuplicateCorr)
	args = appendProbability(args, "corrupt", n.Corrupt, n.CorruptCorr)
	if n.Rate != "" {
		args = append(args, "rate", n.Rate)
	}
	return args, nil
}

func appendProbability(args []string, name string, value, correlation float32) []string {
	if value > 0 {
		args = append(args, name, fmt.Sprintf("%f", value))
		if correlation > 0 {
			args = append(args, fmt.Sprintf("%f", correlation))
		}
	}
	return args
}
