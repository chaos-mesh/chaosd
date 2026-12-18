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
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestNetworkTCFilters(t *testing.T) {
	type filter struct{ ip, protocol, src, dst string }
	port := filter{"", "tcp", "8080", "443"}
	subnet := filter{"192.0.2.0/24,198.51.100.1", "tcp", "79:81,8080", "443,8000:8010"}
	for _, tc := range []struct {
		name          string
		first, second filter
		conflict      bool
	}{
		{"source ports merged by daemon", port, filter{"", "tcp", "9090", "443"}, true},
		{"same filter chains", port, port, false},
		{"equivalent sources", filter{"", "tcp", "80,81", ""}, filter{"", "tcp", "80:81", ""}, false},
		{"same target, different sets", subnet, subnet, true},
		{"global and filtered", filter{}, subnet, false},
		{"CIDR and port boundaries", subnet, filter{"192.0.2.1", "tcp", "81:82", "8010"}, true},
		{"wildcard protocol", subnet, filter{"198.51.100.1", "all", "", ""}, true},
		{"unrestricted address", subnet, port, true},
		{"disjoint addresses", subnet, filter{"192.0.3.1", "tcp", "80", "443"}, false},
		{"disjoint protocols", subnet, filter{"192.0.2.1", "udp", "80", "443"}, false},
		{"disjoint source ports", subnet, filter{"192.0.2.1", "tcp", "82:85", "443"}, false},
		{"disjoint destination ports", subnet, filter{"192.0.2.1", "tcp", "80", "7999,8011"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &recordingDaemon{}
			s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "filters.db"), d)
			start := func(action string, f filter) (string, error) {
				c := core.NewNetworkCommand()
				c.Action, c.Device = action, "test1"
				c.IPAddress, c.IPProtocol, c.SourcePort, c.EgressPort = f.ip, f.protocol, f.src, f.dst
				c.Latency, c.Percent = "10ms", "1"
				c.CompleteDefaults()
				require.NoError(t, c.Validate())
				return s.ExecuteAttack(NetworkAttack, c, core.ServerMode)
			}
			_, err := start(core.NetworkDelayAction, tc.first)
			require.NoError(t, err)
			first, sets := d.tcs[0], len(d.sets)
			uid, err := start(core.NetworkLossAction, tc.second)
			if tc.conflict {
				require.ErrorContains(t, err, "traffic control")
				require.Len(t, d.sets, sets)
				require.Len(t, d.tcs, 1)
				require.Same(t, first, d.tcs[0])
				return
			}
			require.NoError(t, err)
			require.Len(t, d.tcs, 2)
			require.NoError(t, s.RecoverAttack(uid))
			require.Len(t, d.tcs, 1)
			require.Equal(t, first, d.tcs[0])
		})
	}
}

func TestNetworkTCFiltersOnlyCheckNewRule(t *testing.T) {
	rules := []*pb.Tc{
		{Device: "test1", Protocol: "tcp", SourcePort: "80"},
		{Device: "test1", Protocol: "tcp", SourcePort: "81"},
		{Device: "test1", Protocol: "udp"},
	}
	require.NoError(t, validateTCFilters(rules, nil))
}
