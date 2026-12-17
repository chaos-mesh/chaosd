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
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestNetworkRecoveryDuringLookup(t *testing.T) {
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	uid, err := s.ExecuteAttack(NetworkAttack, testPartition(), core.ServerMode)
	require.NoError(t, err)

	// Intercept net.LookupIP without sending DNS traffic. Hold both A and AAAA queries.
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	original := net.DefaultResolver
	defer func() { net.DefaultResolver = original }()
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		once.Do(func() { close(started) })
		<-release
		return nil, errors.New("mock DNS failure")
	}}

	applied := make(chan error, 1)
	go func() {
		b := testPartition()
		b.IPAddress, b.Hostname = "", "slow.example.test."
		_, err := s.ExecuteAttack(NetworkAttack, b, core.ServerMode)
		applied <- err
	}()
	select {
	case <-started:
	case err := <-applied:
		t.Fatalf("attack returned before lookup: %v", err)
	}

	recovered := make(chan error, 1)
	go func() { recovered <- s.RecoverAttack(uid) }()
	select {
	case err = <-recovered:
		close(release)
	case <-time.After(3 * time.Second):
		close(release)
		err = <-recovered
		t.Error("recovery blocked on an unrelated DNS lookup")
	}
	require.ErrorContains(t, <-applied, "mock DNS failure")
	require.NoError(t, err)
	require.Empty(t, d.chains)
}
