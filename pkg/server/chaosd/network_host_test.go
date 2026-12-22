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
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	"github.com/stretchr/testify/require"
)

type networkCommands struct {
	calls  []string
	output map[string]string
	fail   map[string]string
}

func (c *networkCommands) run(_ context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	c.calls = append(c.calls, cmd)
	if msg, ok := c.fail[cmd]; ok {
		return msg, errors.New(msg)
	}
	return c.output[cmd], nil
}

func TestFlushIPSets(t *testing.T) {
	req := &pb.IPSetsRequest{Ipsets: []*pb.IPSet{{Name: "group", Type: "hash:net", Cidrs: []string{"192.0.2.0/24"}}}}
	c := &networkCommands{}
	h := &hostNetwork{run: c.run}
	_, err := h.FlushIPSets(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, []string{
		"ipset create groupold hash:net",
		"ipset add groupold 192.0.2.0/24 -exist",
		"ipset rename groupold group",
	}, c.calls)

	c.calls = nil
	c.fail = map[string]string{
		"ipset create groupold hash:net": "set with the same name already exists",
		"ipset rename groupold group":    "a set with the new name already exists",
	}
	_, err = h.FlushIPSets(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, []string{
		"ipset create groupold hash:net",
		"ipset flush groupold",
		"ipset add groupold 192.0.2.0/24 -exist",
		"ipset rename groupold group",
		"ipset swap groupold group",
		"ipset destroy groupold",
	}, c.calls)

	c.calls = nil
	c.fail["ipset swap groupold group"] = "swap failed"
	_, err = h.FlushIPSets(t.Context(), req)
	require.ErrorContains(t, err, "swap failed")
	require.NotContains(t, c.calls, "ipset destroy groupold")
}

func TestSetIptablesChains(t *testing.T) {
	c := &networkCommands{
		output: map[string]string{"iptables -w 5 -S INPUT": "-A INPUT -j CHAOS-INPUT\n"},
		fail:   map[string]string{"iptables -w 5 -N CHAOS-INPUT": "iptables: Chain already exists."},
	}
	h := &hostNetwork{run: c.run}
	_, err := h.SetIptablesChains(t.Context(), &pb.IptablesChainsRequest{Chains: []*pb.Chain{
		{Name: "allow", Direction: pb.Chain_INPUT, Device: "en1", Ipsets: []string{"a", "b"}, Protocol: "tcp", TcpFlags: "SYN,ACK SYN", Target: "ACCEPT"},
		{Name: "drop", Direction: pb.Chain_OUTPUT, Target: "DROP", Ipsets: []string{""}},
	}})
	require.NoError(t, err)
	require.NotContains(t, c.calls, "iptables -w 5 -A INPUT -j CHAOS-INPUT")
	require.Contains(t, c.calls, "iptables -w 5 -A OUTPUT -j CHAOS-OUTPUT")
	for _, set := range []string{"a", "b"} {
		require.Contains(t, c.calls, "iptables -w 5 -A allow -i en1 -m set --match-set "+set+" src,dst --protocol tcp --tcp-flags SYN,ACK SYN -j ACCEPT")
	}
	require.Contains(t, c.calls, "iptables -w 5 -A CHAOS-INPUT -j allow")
	require.Contains(t, c.calls, "iptables -w 5 -A drop -o eth0 -j DROP")
	require.Contains(t, c.calls, "iptables -w 5 -A CHAOS-OUTPUT -j drop")

	c.calls = nil
	_, err = h.SetIptablesChains(t.Context(), &pb.IptablesChainsRequest{})
	require.NoError(t, err)
	require.Contains(t, c.calls, "iptables -w 5 -F CHAOS-INPUT")
	require.Contains(t, c.calls, "iptables -w 5 -F CHAOS-OUTPUT")
	require.NotContains(t, c.calls, "iptables -w 5 -A CHAOS-OUTPUT -j drop")

	c.fail["iptables -w 5 -A OUTPUT -j CHAOS-OUTPUT"] = "jump failed"
	_, err = h.SetIptablesChains(t.Context(), &pb.IptablesChainsRequest{})
	require.ErrorContains(t, err, "jump failed")
}

func TestSetTcsFlush(t *testing.T) {
	c := &networkCommands{fail: map[string]string{
		"tc qdisc del dev a root": "Error: Cannot delete qdisc with handle of zero.",
		"tc qdisc del dev b root": "RTNETLINK answers: No such file or directory",
		"tc qdisc del dev c root": "first failure",
		"tc qdisc del dev d root": "second failure",
	}}
	h := &hostNetwork{run: c.run, interfaces: func() ([]net.Interface, error) {
		return []net.Interface{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}, nil
	}}
	req := &pb.TcsRequest{Tcs: []*pb.Tc{{Netem: &pb.Netem{Loss: 10}}}}
	_, err := h.SetTcs(t.Context(), req)
	require.ErrorContains(t, err, "first failure")
	require.Equal(t, []string{"tc qdisc del dev a root", "tc qdisc del dev b root", "tc qdisc del dev c root", "tc qdisc del dev d root"}, c.calls)

	delete(c.fail, "tc qdisc del dev c root")
	delete(c.fail, "tc qdisc del dev d root")
	_, err = h.SetTcs(t.Context(), req)
	require.NoError(t, err)
	require.Contains(t, c.calls, "tc qdisc add dev eth0 root handle 1: netem loss 10.000000")
}

func TestSetTcsSourcePortGroups(t *testing.T) {
	c := &networkCommands{}
	h := &hostNetwork{run: c.run, interfaces: func() ([]net.Interface, error) { return nil, nil }}
	filtered := func(source string, loss float32) *pb.Tc {
		return &pb.Tc{Device: "en1", Ipset: "dst", Protocol: "tcp", SourcePort: source, EgressPort: "80,443", Netem: &pb.Netem{Loss: loss}}
	}
	_, err := h.SetTcs(t.Context(), &pb.TcsRequest{Tcs: []*pb.Tc{
		filtered("123", 1),
		{Device: "en1", Type: pb.Tc_BANDWIDTH, Tbf: &pb.Tbf{Rate: "3mbps", Buffer: 1000, Limit: 10000, PeakRate: 32000000, MinBurst: 1500}},
		filtered("456", 2),
		filtered("123", 3),
		{Device: "en2", Netem: &pb.Netem{Time: "1m30s"}},
	}})
	require.NoError(t, err)
	require.Contains(t, c.calls, "tc qdisc add dev en2 root handle 1: netem delay 90s")
	require.Contains(t, c.calls, "tc qdisc add dev en1 root handle 1: tbf rate 3mbps burst 1000 limit 10000 peakrate 32000000 mtu 1500")
	require.Contains(t, c.calls, "tc qdisc add dev en1 parent 1: handle 2: prio bands 5 priomap 1 2 2 2 1 2 0 0 1 1 1 1 1 1 1 1")
	require.Contains(t, c.calls, "tc qdisc add dev en1 parent 2:3 handle 5: sfq")
	require.Contains(t, c.calls, "tc qdisc add dev en1 parent 2:4 handle 6: netem loss 1.000000")
	require.Contains(t, c.calls, "tc qdisc add dev en1 parent 6: handle 7: netem loss 3.000000")
	require.Contains(t, c.calls, "tc qdisc add dev en1 parent 2:5 handle 8: netem loss 2.000000")
	require.Contains(t, c.calls, "iptables -w 5 -A TC-TABLES-0 -o en1 -m set --match-set dst dst,dst --protocol tcp --source-port 123 -m multiport --destination-ports 80,443 -j CLASSIFY --set-class 2:4")
	require.Contains(t, c.calls, "iptables -w 5 -A TC-TABLES-1 -o en1 -m set --match-set dst dst,dst --protocol tcp --source-port 456 -m multiport --destination-ports 80,443 -j CLASSIFY --set-class 2:5")
}

func TestNetemArgs(t *testing.T) {
	args, err := netemArgs(&pb.Netem{
		Time: "0.5s", Jitter: "500ns", DelayCorr: 10, Reorder: 20, ReorderCorr: 5, Gap: 2, Limit: 30,
		Loss: 4, LossCorr: 3, Duplicate: 2, Corrupt: 1, Rate: "3mbps",
	})
	require.NoError(t, err)
	require.Equal(t, "netem delay 500ms 1us 10.000000 reorder 20.000000 5.000000 gap 2 limit 30 loss 4.000000 3.000000 duplicate 2.000000 corrupt 1.000000 rate 3mbps", strings.Join(args, " "))
	for _, n := range []*pb.Netem{{Time: "-1ms"}, {Jitter: "invalid"}} {
		_, err := netemArgs(n)
		require.Error(t, err)
	}
}
