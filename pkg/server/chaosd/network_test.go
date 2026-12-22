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
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/emptypb"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/scheduler"
	"github.com/chaos-mesh/chaosd/pkg/store/dbstore"
	"github.com/chaos-mesh/chaosd/pkg/store/experiment"
	"github.com/chaos-mesh/chaosd/pkg/store/network"
)

func TestTimedNICDownSurvivesParentExit(t *testing.T) {
	if dir := os.Getenv("CHAOSD_TEST_NIC_DIR"); dir != "" {
		// Only the mock tools below are available to the attack.
		t.Setenv("PATH", dir)
		options := &core.NetworkCommand{Device: "mock0"}
		options.Action = core.NetworkNICDownAction
		options.Duration = "500ms"
		require.NoError(t, NetworkAttack.Attack(options, Environment{AttackUid: testNICUID, Chaos: &Server{}}))
		if os.Getenv("CHAOSD_TEST_NIC_WAIT") == "1" {
			select {}
		}
		return
	}

	t.Run("parent exits normally", func(t *testing.T) {
		testTimedNICDown(t, 0)
	})
	t.Run("parent killed", func(t *testing.T) {
		testTimedNICDown(t, syscall.SIGKILL)
	})
	t.Run("terminal interrupt", func(t *testing.T) {
		testTimedNICDown(t, syscall.SIGINT)
	})
}

func testTimedNICDown(t *testing.T, sig syscall.Signal) {
	dir := t.TempDir()
	require.NoError(t, os.Symlink("/bin/bash", filepath.Join(dir, "bash")))
	for name, script := range map[string]string{
		"ifconfig": `if [ "$#" -eq 1 ]; then
	printf '%s: flags=4163<UP,RUNNING>  mtu 1500\n        inet 192.0.2.1  netmask 255.255.255.0\n' "$1"
	exit 0
fi
echo "$*" >> calls`,
		"sleep": `trap 'exit 130' INT
echo "sleep $*" >> calls
while [ -d "$CHAOSD_TEST_NIC_DIR" ] && [ ! -f resume ]; do /bin/sleep 0.02; done`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700))
	}

	binary, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	parent := exec.CommandContext(ctx, binary, "-test.run=^TestTimedNICDownSurvivesParentExit$")
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	parent.Dir = dir
	env := append(os.Environ(), "CHAOSD_TEST_NIC_DIR="+dir)
	if sig != 0 {
		env = append(env, "CHAOSD_TEST_NIC_WAIT=1")
	}
	parent.Env = env
	require.NoError(t, parent.Start())
	defer func() {
		if parent.ProcessState == nil {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	}()

	waitForCalls := func(want string) {
		t.Helper()
		require.Eventually(t, func() bool {
			got, _ := os.ReadFile(filepath.Join(dir, "calls"))
			return string(got) == want
		}, 5*time.Second, 10*time.Millisecond, "expected mock commands %q", want)
	}
	const waiting = "mock0 down\nsleep 0.5\n"
	waitForCalls(waiting)
	switch sig {
	case 0:
		require.NoError(t, parent.Wait())
	case syscall.SIGINT:
		// Ctrl+C targets the whole foreground group. Only signal our isolated helper group.
		pgid, err := syscall.Getpgid(parent.Process.Pid)
		require.NoError(t, err)
		require.Greater(t, pgid, 1)
		require.Equal(t, parent.Process.Pid, pgid)
		require.NotEqual(t, syscall.Getpgrp(), pgid)
		require.NoError(t, syscall.Kill(-pgid, sig))
		require.Error(t, parent.Wait())
	default:
		require.NoError(t, parent.Process.Signal(sig))
		require.Error(t, parent.Wait())
	}
	require.NoError(t, ctx.Err())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "resume"), nil, 0600))
	waitForCalls(waiting + "mock0 192.0.2.1 up\n")
}

type failingTCQueryStore struct {
	core.TCRuleStore
	err error
}

func (s *failingTCQueryStore) List(context.Context) ([]*core.TCRule, error) {
	return nil, s.err
}

func TestRecoverTCQueryFailure(t *testing.T) {
	queryErr := errors.New("TC rule query failed")
	server := &Server{tcRule: &failingTCQueryStore{err: queryErr}}
	if _, err := server.savedRules(); !errors.Is(err, queryErr) {
		t.Fatalf("savedRules error = %v, want query error", err)
	}
}

type recordingDaemon struct {
	pb.UnimplementedChaosDaemonServer
	mu     sync.Mutex
	failTC int
	setDNS func() error
	dns    []*pb.SetDNSServerRequest
	chains []*pb.Chain
	sets   map[string][]string
	tcs    []*pb.Tc
}

func (d *recordingDaemon) SetDNSServer(_ context.Context, req *pb.SetDNSServerRequest) (*emptypb.Empty, error) {
	d.dns = append(d.dns, req)
	if d.setDNS != nil {
		return nil, d.setDNS()
	}
	return &emptypb.Empty{}, nil
}

func (d *recordingDaemon) FlushIPSets(_ context.Context, req *pb.IPSetsRequest) (*emptypb.Empty, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sets == nil {
		d.sets = make(map[string][]string)
	}
	for _, set := range req.Ipsets {
		d.sets[set.Name] = set.Cidrs
	}
	return &emptypb.Empty{}, nil
}

func (d *recordingDaemon) SetIptablesChains(_ context.Context, req *pb.IptablesChainsRequest) (*emptypb.Empty, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.chains = req.Chains
	return &emptypb.Empty{}, nil
}

func (d *recordingDaemon) SetTcs(_ context.Context, req *pb.TcsRequest) (*emptypb.Empty, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failTC > 0 {
		d.failTC--
		d.tcs = nil
		return nil, errors.New("TC replay failed")
	}
	d.tcs = req.Tcs
	return &emptypb.Empty{}, nil
}

func TestNetworkDNS(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hosts  bool
		server string
	}{
		{"hosts only", true, ""},
		{"server only", false, "192.0.2.2"},
		{"both with former default", true, "123.123.123.123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, d, hosts := dnsServer(t)
			cmd := core.NewNetworkCommand()
			cmd.Action, cmd.DNSServer = core.NetworkDNSAction, tc.server
			if tc.hosts {
				cmd.DNSDomainName, cmd.DNSIp = "example.test", "192.0.2.1"
			}
			cmd.CompleteDefaults()
			require.NoError(t, cmd.Validate())
			uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.CommandMode)
			require.NoError(t, err)
			got, err := os.ReadFile(hosts)
			require.NoError(t, err)
			if tc.hosts {
				require.Contains(t, string(got), "192.0.2.1\texample.test")
			} else {
				require.Equal(t, originalHosts, string(got))
			}
			want := originalResolver
			if tc.server != "" {
				want = "nameserver " + tc.server + "\n"
			}
			requireResolver(t, hosts, want)
			require.NoError(t, s.RecoverAttack(uid))
			requireResolver(t, hosts, originalResolver)
			got, err = os.ReadFile(hosts)
			require.NoError(t, err)
			require.Equal(t, originalHosts, string(got))
			if tc.server == "" {
				require.Empty(t, d.dns)
			} else {
				require.Equal(t, []*pb.SetDNSServerRequest{
					{Enable: true, DnsServer: tc.server},
					{Enable: false},
				}, d.dns)
			}
		})
	}
}

func openNetworkServer(t *testing.T, path string, d *recordingDaemon) (*Server, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	store := &dbstore.DB{DB: db}
	exps, runs := experiment.NewStore(store), experiment.NewRunStore(store)
	s := NewServer(nil, exps, runs, network.NewIPSetRuleStore(store), network.NewIptablesRuleStore(store),
		network.NewTCRuleStore(store), nil, scheduler.NewScheduler(runs, exps))
	s.svr = d
	return s, db
}

func TestNetworkReplay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		device string
	}{
		{"same interface", "test1"},
		{"different interfaces", "test2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &recordingDaemon{}
			path := filepath.Join(t.TempDir(), "network.db")
			s, db := openNetworkServer(t, path, d)
			start := func(cmd *core.NetworkCommand) string {
				t.Helper()
				cmd.CompleteDefaults()
				require.NoError(t, cmd.Validate())
				uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
				require.NoError(t, err)
				return uid
			}

			a := core.NewNetworkCommand()
			a.Action, a.Direction, a.Device = core.NetworkPartitionAction, "both", "test1"
			// The two experiments differ only in the last digit of their UIDs.
			a.UID = "12345678-1234-4abc-8000-000000000001"
			a.IPAddress, a.IPProtocol, a.AcceptTCPFlags = "192.0.2.1", "tcp", "SYN,ACK SYN"
			uid := start(a)
			chains := d.chains
			require.Len(t, chains, 4)
			require.Equal(t, "ACCEPT", chains[0].Target)
			require.Equal(t, "DROP", chains[1].Target)
			var rows core.IptablesRuleList
			require.NoError(t, db.Order("id").Find(&rows).Error)
			require.Equal(t, chains, rows.ToChains())

			b := core.NewNetworkCommand()
			b.Action, b.Device, b.Latency = core.NetworkDelayAction, "test1", "10ms"
			b.UID, b.IPAddress = "12345678-1234-4abc-8000-000000000002", "192.0.2.2"
			b.IPProtocol, b.SourcePort, b.EgressPort = "tcp", "8080", "443"
			bid := start(b)
			assert.Equal(t, chains, d.chains)
			require.Len(t, d.tcs, 1)
			delay := d.tcs[0]
			assert.Equal(t, []string{"192.0.2.1/32"}, d.sets[d.chains[0].Ipsets[0]])
			assert.Equal(t, []string{"192.0.2.2/32"}, d.sets[delay.Ipset])
			assert.LessOrEqual(t, len(delay.Ipset+"old"), 31)

			c := core.NewNetworkCommand()
			c.Action, c.Device, c.Percent = core.NetworkLossAction, tc.device, "1"
			cid := start(c)
			require.Len(t, d.tcs, 2)
			assert.Equal(t, delay, d.tcs[0])
			require.NoError(t, s.RecoverAttack(cid))
			assert.Equal(t, []*pb.Tc{delay}, d.tcs)

			c.Schedule, c.Duration = "@every 1h", "1ms"
			schedule := start(c)
			s.Cron.Entries()[0].Job.Run()
			runs, err := s.ExpRun.ListByExperimentUID(t.Context(), schedule)
			require.NoError(t, err)
			require.Len(t, runs, 1)
			require.Equal(t, core.RunRecovered, runs[0].Status)
			require.Equal(t, []*pb.Tc{delay}, d.tcs)
			require.Equal(t, chains, d.chains)

			require.NoError(t, s.RecoverAttack(bid))
			assert.Equal(t, chains, d.chains)
			assert.Equal(t, []string{"192.0.2.1/32"}, d.sets[d.chains[0].Ipsets[0]])
			require.Empty(t, d.tcs)
			require.NoError(t, s.RecoverAttack(uid))
			require.Empty(t, d.chains)
		})
	}
}

func TestNetworkReplayConflict(t *testing.T) {
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	cmd := core.NewNetworkCommand()
	cmd.Action, cmd.Device, cmd.Latency, cmd.IPProtocol = core.NetworkDelayAction, "test1", "10ms", "tcp"
	cmd.CompleteDefaults()
	_, err := s.ExecuteAttack(NetworkAttack, cmd, core.CommandMode)
	require.NoError(t, err)

	cmd.Device = "test2"
	d.chains, d.tcs = nil, nil
	_, err = s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.ErrorContains(t, err, "filtered")
	require.Nil(t, d.chains)
	require.Nil(t, d.tcs)
}

func testPartition() *core.NetworkCommand {
	cmd := core.NewNetworkCommand()
	cmd.Action, cmd.Direction, cmd.Device = core.NetworkPartitionAction, "both", "test1"
	cmd.IPAddress = "192.0.2.2"
	return cmd
}

func TestNetworkRollback(t *testing.T) {
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	a := testPartition()
	a.IPAddress = "192.0.2.1"
	_, err := s.ExecuteAttack(NetworkAttack, a, core.CommandMode)
	require.NoError(t, err)
	delay := core.NewNetworkCommand()
	delay.Action, delay.Device, delay.Latency = core.NetworkDelayAction, "test2", "10ms"
	delay.CompleteDefaults()
	_, err = s.ExecuteAttack(NetworkAttack, delay, core.CommandMode)
	require.NoError(t, err)
	chains, tcs := d.chains, d.tcs

	d.failTC = 1
	uid, err := s.ExecuteAttack(NetworkAttack, testPartition(), core.ServerMode)
	require.ErrorContains(t, err, "TC replay failed")
	exp, err := s.expStore.FindByUid(t.Context(), uid)
	require.NoError(t, err)
	require.Equal(t, core.Error, exp.Status)
	assert.Equal(t, chains, d.chains)
	assert.Equal(t, tcs, d.tcs)
	rows, err := s.iptablesRule.FindByExperiment(t.Context(), uid)
	require.NoError(t, err)
	assert.Empty(t, rows)
	sets, err := s.ipsetRule.FindByExperiment(t.Context(), uid)
	require.NoError(t, err)
	assert.Empty(t, sets)
}

func TestNetworkRollbackPartialWrite(t *testing.T) {
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	require.NoError(t, db.Exec(`CREATE TRIGGER fail_input BEFORE INSERT ON iptables_rules
		WHEN NEW.direction = 'INPUT' BEGIN SELECT RAISE(ABORT, 'input insert failed'); END`).Error)
	_, err := s.ExecuteAttack(NetworkAttack, testPartition(), core.CommandMode)
	require.ErrorContains(t, err, "input insert failed")
	require.Empty(t, d.chains)
	chains, err := s.iptablesRule.List(t.Context())
	require.NoError(t, err)
	require.Empty(t, chains)
	sets, err := s.ipsetRule.List(t.Context())
	require.NoError(t, err)
	require.Empty(t, sets)
}

type pausedDaemon struct {
	*recordingDaemon
	once            sync.Once
	entered, resume chan struct{}
}

func (d *pausedDaemon) SetIptablesChains(ctx context.Context, req *pb.IptablesChainsRequest) (*emptypb.Empty, error) {
	d.once.Do(func() {
		close(d.entered)
		<-d.resume
	})
	return d.recordingDaemon.SetIptablesChains(ctx, req)
}

func TestNetworkConcurrentRecovery(t *testing.T) {
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	uid, err := s.ExecuteAttack(NetworkAttack, testPartition(), core.ServerMode)
	require.NoError(t, err)

	// Pause B after reading A's rules. A recovery must wait for B to commit.
	gate := &pausedDaemon{recordingDaemon: d, entered: make(chan struct{}), resume: make(chan struct{})}
	s.svr = gate
	applied, recovered := make(chan error, 1), make(chan error, 1)
	go func() {
		b := core.NewNetworkCommand()
		b.Action, b.Device, b.Latency = core.NetworkDelayAction, "test1", "10ms"
		b.CompleteDefaults()
		_, err := s.ExecuteAttack(NetworkAttack, b, core.ServerMode)
		applied <- err
	}()
	select {
	case <-gate.entered:
	case err := <-applied:
		t.Fatalf("attack returned before setting chains: %v", err)
	}
	go func() { recovered <- s.RecoverAttack(uid) }()
	select {
	case err := <-recovered:
		close(gate.resume)
		<-applied
		t.Fatalf("recovery ran while B was applying rules: %v, remaining chains: %v", err, d.chains)
	case <-time.After(150 * time.Millisecond):
		close(gate.resume)
	}
	require.NoError(t, <-applied)
	require.NoError(t, <-recovered)
	require.Empty(t, d.chains)
	require.Len(t, d.tcs, 1)
}
