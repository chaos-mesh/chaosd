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

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestNetworkBandwidthReplay(t *testing.T) {
	d := &recordingDaemon{}
	path := filepath.Join(t.TempDir(), "network.db")
	s, _ := openNetworkServer(t, path, d)
	a := core.NewNetworkCommand()
	a.Action, a.Device = core.NetworkBandwidthAction, "test1"
	a.Rate, a.Limit, a.Buffer = "3mbps", 10000, 1500
	a.Peakrate, a.Minburst = new(uint64(32000000)), new(uint32(1500))
	a.CompleteDefaults()
	require.NoError(t, a.Validate())
	_, err := s.ExecuteAttack(NetworkAttack, a, core.CommandMode)
	require.NoError(t, err)
	require.Len(t, d.tcs, 1)
	original := d.tcs[0]
	require.Equal(t, a.Rate, original.GetTbf().GetRate())

	s, _ = openNetworkServer(t, path, d)
	b := core.NewNetworkCommand()
	b.Action, b.Device, b.Latency = core.NetworkDelayAction, "test2", "10ms"
	b.CompleteDefaults()
	require.NoError(t, b.Validate())
	uid, err := s.ExecuteAttack(NetworkAttack, b, core.ServerMode)
	require.NoError(t, err)
	require.Len(t, d.tcs, 2)
	require.Equal(t, original, d.tcs[0])
	require.NoError(t, s.RecoverAttack(uid))
	require.Len(t, d.tcs, 1)
	require.Equal(t, original, d.tcs[0])
}
