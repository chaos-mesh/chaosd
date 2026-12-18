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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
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
		require.NoError(t, NetworkAttack.Attack(options, Environment{Chaos: &Server{}}))
		return
	}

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
		"awk":      `echo 192.0.2.1`,
		"ifconfig": `if [ "$#" -gt 1 ]; then echo "$*" >> calls; fi`,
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
	parent.Env = append(os.Environ(), "CHAOSD_TEST_NIC_DIR="+dir)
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
	if sig == syscall.SIGINT {
		// Ctrl+C targets the whole foreground group. Only signal our isolated helper group.
		pgid, err := syscall.Getpgid(parent.Process.Pid)
		require.NoError(t, err)
		require.Greater(t, pgid, 1)
		require.Equal(t, parent.Process.Pid, pgid)
		require.NotEqual(t, syscall.Getpgrp(), pgid)
		require.NoError(t, syscall.Kill(-pgid, sig))
	} else {
		require.NoError(t, parent.Process.Signal(sig))
	}
	require.Error(t, parent.Wait())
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
	// A nil daemon makes any SetTcs call fail before it can change host rules.
	server := &Server{ruleLockPath: filepath.Join(t.TempDir(), "network.lock"), tcRule: &failingTCQueryStore{err: queryErr}}
	if _, err := server.savedRules(); !errors.Is(err, queryErr) {
		t.Fatalf("savedRules error = %v, want query error", err)
	}
}

type recordingDaemon struct {
	pb.UnimplementedChaosDaemonServer
	mu      sync.Mutex
	failTC  int
	failDNS func() error
	dns     []*pb.SetDNSServerRequest
	chains  []*pb.Chain
	sets    map[string][]string
	tcs     []*pb.Tc
}

func (d *recordingDaemon) SetDNSServer(_ context.Context, req *pb.SetDNSServerRequest) (*emptypb.Empty, error) {
	d.dns = append(d.dns, req)
	if d.failDNS != nil {
		return nil, d.failDNS()
	}
	return &emptypb.Empty{}, nil
}

func (d *recordingDaemon) FlushIPSets(_ context.Context, req *pb.IPSetsRequest) (*emptypb.Empty, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sets == nil {
		d.sets = make(map[string][]string)
	}
	// The daemon replaces the contents of a set with the same name.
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
		d.tcs = nil // SetTcs flushes existing rules before adding the new ones.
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
			d := &recordingDaemon{}
			s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "dns.db"), d)
			attack := networkAttack{hostsPath: filepath.Join(t.TempDir(), "hosts")}
			const original = "127.0.0.1 localhost\n"
			require.NoError(t, os.WriteFile(attack.hostsPath, []byte(original), 0600))
			cmd := core.NewNetworkCommand()
			cmd.Action, cmd.DNSServer = core.NetworkDNSAction, tc.server
			if tc.hosts {
				cmd.DNSDomainName, cmd.DNSIp = "example.test", "192.0.2.1"
			}
			cmd.CompleteDefaults()
			require.NoError(t, cmd.Validate())
			uid, err := s.ExecuteAttack(attack, cmd, core.CommandMode)
			require.NoError(t, err)
			got, err := os.ReadFile(attack.hostsPath)
			require.NoError(t, err)
			if tc.hosts {
				require.Contains(t, string(got), "192.0.2.1\texample.test")
			} else {
				require.Equal(t, original, string(got))
			}
			exp, err := s.expStore.FindByUid(t.Context(), uid)
			require.NoError(t, err)
			require.NoError(t, attack.Recover(*exp, s.newEnvironment(uid)))
			got, err = os.ReadFile(attack.hostsPath)
			require.NoError(t, err)
			require.Equal(t, original, string(got))
			if tc.server == "" {
				require.Len(t, d.dns, 0)
			} else {
				require.Equal(t, []*pb.SetDNSServerRequest{{Enable: true, DnsServer: tc.server}, {}}, d.dns)
			}
		})
	}
}

func TestNetworkDNSRollback(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		for _, blockRestore := range []bool{false, true} {
			name := fmt.Sprintf("scheduled=%t/blocked=%t", scheduled, blockRestore)
			t.Run(name, func(t *testing.T) {
				d := &recordingDaemon{}
				dir := t.TempDir()
				s, _ := openNetworkServer(t, filepath.Join(dir, "dns.db"), d)
				hosts := filepath.Join(dir, "hosts")
				original := []byte("127.0.0.1 localhost\n")
				require.NoError(t, os.WriteFile(hosts, original, 0600))
				old := NetworkAttack
				NetworkAttack = networkAttack{hostsPath: hosts}
				t.Cleanup(func() { NetworkAttack = old })

				cmd := core.NewNetworkCommand()
				cmd.Action, cmd.DNSServer = core.NetworkDNSAction, "192.0.2.10"
				cmd.DNSDomainName, cmd.DNSIp = "example.test", "192.0.2.1"
				if scheduled {
					cmd.Schedule, cmd.Duration = "@every 1h", "1m"
				}
				d.failDNS = func() error {
					if blockRestore {
						// Block replacement of the hosts file while leaving the backup intact.
						require.NoError(t, os.Rename(hosts, hosts+".mapped"))
						require.NoError(t, os.Mkdir(hosts, 0700))
					}
					return errors.New("resolver update failed")
				}
				uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
				if scheduled {
					require.NoError(t, err)
					s.Cron.Entries()[0].Job.Run()
				} else {
					require.ErrorContains(t, err, "resolver update failed")
				}
				if blockRestore {
					if !scheduled {
						require.ErrorContains(t, err, "retry recovery with UID "+uid)
					}
					require.NoError(t, os.Remove(hosts))
					require.NoError(t, os.Rename(hosts+".mapped", hosts))
					require.Empty(t, s.Cron.Entries())
					retry := testPartition()
					retry.UID = uid
					_, err = s.ExecuteAttack(NetworkAttack, retry, core.ServerMode)
					require.ErrorContains(t, err, "already in use")
					require.NoError(t, s.RecoverAttack(uid))
					_, err = s.ExecuteAttack(NetworkAttack, retry, core.ServerMode)
					require.NoError(t, err)
				}
				got, err := os.ReadFile(hosts)
				require.NoError(t, err)
				require.Equal(t, original, got)
				require.NoFileExists(t, hosts+".chaosd."+uid)
				require.Len(t, d.dns, 1)
			})
		}
	}
}

func TestNetworkDNSLegacyRecovery(t *testing.T) {
	// v1.0 stored the exported Go field names before DNS received JSON tags.
	exp := core.Experiment{Kind: core.NetworkAttack, Uid: uuid.NewString(), Action: core.NetworkDNSAction, Status: core.Success,
		RecoverCommand: `{"action":"dns","kind":"network","DNSServer":"123.123.123.123","DNSHost":"example.test","DNSIp":"192.0.2.1"}`}
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, filepath.Join(t.TempDir(), "dns.db"), d)
	require.NoError(t, s.expStore.Set(t.Context(), &exp))
	attack := networkAttack{hostsPath: filepath.Join(t.TempDir(), "hosts")}
	require.NoError(t, os.WriteFile(attack.hostsPath+".chaosd."+exp.Uid, []byte("original"), 0600))
	require.NoError(t, attack.Recover(exp, s.newEnvironment(exp.Uid)))
	require.Equal(t, []*pb.SetDNSServerRequest{{}}, d.dns)
	got, err := os.ReadFile(attack.hostsPath)
	require.NoError(t, err)
	require.Equal(t, "original", string(got))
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
	s.ruleLockPath = path + ".lock"
	return s, db
}

func TestNetworkReplay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
		device string
	}{
		{"same interface", false, "test1"},
		{"different interfaces", false, "test2"},
		{"legacy database", true, "test1"},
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
			if tc.legacy {
				// Recreate the original set name as well as the legacy schema.
				oldName := "chaos-" + uid[:16]
				name := chains[0].Ipsets[0]
				d.sets[oldName] = d.sets[name]
				delete(d.sets, name)
				for _, chain := range chains {
					chain.Ipsets = []string{oldName}
				}
				require.NoError(t, db.Model(&core.IPSetRule{}).Where("experiment = ?", uid).Update("name", oldName).Error)
				require.NoError(t, db.Model(&core.IptablesRule{}).Where("experiment = ?", uid).Update("IPSets", oldName).Error)
				for _, col := range []string{"network_pending", "network_run"} {
					require.NoError(t, db.Exec("ALTER TABLE experiments DROP COLUMN "+col).Error)
				}
				for _, col := range []string{"target", "device", "tcp_flags"} {
					require.NoError(t, db.Exec("ALTER TABLE iptables_rules DROP COLUMN "+col).Error)
				}
			}
			sqlDB, err := db.DB()
			require.NoError(t, err)
			require.NoError(t, sqlDB.Close())
			s, db = openNetworkServer(t, path, d)
			if !tc.legacy {
				var rows core.IptablesRuleList
				require.NoError(t, db.Order("id").Find(&rows).Error)
				require.Equal(t, chains, rows.ToChains())
			}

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
	uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.CommandMode)
	require.NoError(t, err)

	cmd.Device = "test2"
	d.chains, d.tcs = nil, nil
	_, err = s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.ErrorContains(t, err, "filtered")
	require.Nil(t, d.chains)
	require.Nil(t, d.tcs)

	require.NoError(t, s.iptablesRule.Set(t.Context(), &core.IptablesRule{Experiment: uuid.NewString()}))
	require.ErrorContains(t, s.RecoverAttack(uid), "cannot reconstruct")
	require.Nil(t, d.chains)
	require.Nil(t, d.tcs)
	rules, err := s.tcRule.FindByExperiment(t.Context(), uid)
	require.NoError(t, err)
	require.Len(t, rules, 1)
}

func testPartition() *core.NetworkCommand {
	cmd := core.NewNetworkCommand()
	cmd.Action, cmd.Direction, cmd.Device = core.NetworkPartitionAction, "both", "test1"
	cmd.IPAddress = "192.0.2.2"
	return cmd
}

func TestNetworkRollback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failures  int
		scheduled bool
	}{
		{"restore previous rules", 1, false},
		{"retry after restart", 2, false},
		{"scheduled retry", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "network.db")
			d := &recordingDaemon{}
			s, _ := openNetworkServer(t, path, d)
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

			b := testPartition()
			if tc.scheduled {
				b.Schedule, b.Duration = "@every 1h", "1ms"
			}
			d.failTC = tc.failures
			uid, err := s.ExecuteAttack(NetworkAttack, b, core.ServerMode)
			if tc.scheduled {
				require.NoError(t, err)
				s.Cron.Entries()[0].Job.Run()
				require.Empty(t, s.Cron.Entries())
			} else {
				require.ErrorContains(t, err, "TC replay failed")
			}
			exp, err := s.expStore.FindByUid(t.Context(), uid)
			require.NoError(t, err)
			require.Equal(t, core.Error, exp.Status)
			assert.Equal(t, chains, d.chains)
			rows, err := s.iptablesRule.FindByExperiment(t.Context(), uid)
			require.NoError(t, err)
			assert.Empty(t, rows)
			sets, err := s.ipsetRule.FindByExperiment(t.Context(), uid)
			require.NoError(t, err)
			assert.Empty(t, sets)
			if tc.failures == 1 {
				require.Error(t, s.RecoverAttack(uid))
			} else {
				require.Contains(t, exp.Message, "rollback")
				require.Contains(t, exp.Message, uid)
				s, _ = openNetworkServer(t, path, d)
				require.NoError(t, s.RecoverAttack(uid))
				require.Equal(t, chains, d.chains)
			}
			require.Equal(t, tcs, d.tcs)
		})
	}
}

func TestNetworkRollbackPartialWrite(t *testing.T) {
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, filepath.Join(t.TempDir(), "network.db"), d)
	// The IP set and OUTPUT chain have been saved when the INPUT insert fails.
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
	entered, resume chan struct{}
}

func (d *pausedDaemon) SetIptablesChains(ctx context.Context, req *pb.IptablesChainsRequest) (*emptypb.Empty, error) {
	close(d.entered)
	<-d.resume
	return d.recordingDaemon.SetIptablesChains(ctx, req)
}

func TestNetworkConcurrentRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.db")
	d := &recordingDaemon{}
	s, _ := openNetworkServer(t, path, d)
	other, _ := openNetworkServer(t, path, d)
	uid, err := s.ExecuteAttack(NetworkAttack, testPartition(), core.ServerMode)
	require.NoError(t, err)

	// Pause B after reading A's rules. A recovery must wait for B to commit.
	gate := &pausedDaemon{d, make(chan struct{}), make(chan struct{})}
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
	go func() { recovered <- other.RecoverAttack(uid) }()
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
