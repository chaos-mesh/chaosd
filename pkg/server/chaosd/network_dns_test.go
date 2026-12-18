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
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

const (
	originalHosts    = "127.0.0.1 localhost\n"
	originalResolver = "nameserver 192.0.2.1\n"
)

func dnsServer(t *testing.T) (*Server, *gorm.DB, *recordingDaemon, string) {
	t.Helper()
	dir := t.TempDir()
	d := &recordingDaemon{}
	s, db := openNetworkServer(t, filepath.Join(dir, "dns.db"), d)
	hosts := filepath.Join(dir, "hosts")
	require.NoError(t, os.WriteFile(hosts, []byte(originalHosts), 0644))
	resolver := filepath.Join(dir, "resolv.conf")
	require.NoError(t, os.WriteFile(resolver, []byte(originalResolver), 0600))
	d.setDNS = func() error {
		req := d.dns[len(d.dns)-1]
		if !req.Enable {
			return errors.New("unexpected legacy resolver restore")
		}
		return os.WriteFile(resolver, []byte("nameserver "+req.DnsServer+"\n"), 0600)
	}
	old := NetworkAttack
	NetworkAttack = networkAttack{hostsPath: hosts}
	t.Cleanup(func() { NetworkAttack = old })
	return s, db, d, hosts
}

func requireResolver(t *testing.T, hosts, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(filepath.Dir(hosts), "resolv.conf"))
	require.NoError(t, err)
	require.Equal(t, want, string(got))
}

func dnsCommand(domain, resolver string) *core.NetworkCommand {
	cmd := core.NewNetworkCommand()
	cmd.Action, cmd.DNSServer = core.NetworkDNSAction, resolver
	if domain != "" {
		cmd.DNSDomainName, cmd.DNSIp = domain, "192.0.2.1"
	}
	return cmd
}

func TestNetworkDNSOwners(t *testing.T) {
	s, _, d, hosts := dnsServer(t)
	other, _ := openNetworkServer(t, filepath.Join(filepath.Dir(hosts), "dns.db"), d)
	a, err := s.ExecuteAttack(NetworkAttack, dnsCommand("first.test", ""), core.ServerMode)
	require.NoError(t, err)
	b, err := other.ExecuteAttack(NetworkAttack, dnsCommand("", "192.0.2.53"), core.CommandMode)
	require.NoError(t, err)
	for _, cmd := range []*core.NetworkCommand{dnsCommand("second.test", ""), dnsCommand("", "192.0.2.54"), dnsCommand("both.test", "192.0.2.55")} {
		_, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
		require.ErrorContains(t, err, "in use")
	}
	require.Len(t, d.dns, 1)
	stale, err := s.expStore.FindByUid(t.Context(), a)
	require.NoError(t, err)
	require.NoError(t, other.RecoverAttack(a))
	// A recovery that read A before the lock must leave a new owner untouched.
	next := dnsCommand("next.test", "")
	next.UID = a
	_, err = other.ExecuteAttack(NetworkAttack, next, core.CommandMode)
	require.NoError(t, err)
	require.NoError(t, NetworkAttack.Recover(*stale, s.newEnvironment(a)))
	mapped, err := os.ReadFile(hosts)
	require.NoError(t, err)
	require.Contains(t, string(mapped), "next.test")
	require.NoError(t, other.RecoverAttack(a))
	require.NoError(t, s.RecoverAttack(b))
	data, err := os.ReadFile(hosts)
	require.NoError(t, err)
	require.Equal(t, originalHosts, string(data))
	requireResolver(t, hosts, originalResolver)
}

func TestNetworkDNSCancelDuringRun(t *testing.T) {
	s, _, d, hosts := dnsServer(t)
	cmd := dnsCommand("", "192.0.2.53")
	cmd.Schedule, cmd.Duration = "@every 1h", "1h"
	uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.NoError(t, err)
	exp, err := s.expStore.FindByUid(t.Context(), uid)
	require.NoError(t, err)
	run := exp.NewRun()
	require.NoError(t, s.ExpRun.NewRun(t.Context(), run))
	factory := scheduledRunFuncs(NetworkAttack, exp, s.newEnvironment(uid))
	funcs, err := factory(run, func(data string) error { run.RecoverCommand = data; return nil })
	require.NoError(t, err)
	require.NoError(t, funcs.Attack())
	require.NoError(t, s.RecoverAttack(uid))
	require.Empty(t, s.Cron.Entries())
	b := dnsCommand("", "192.0.2.54")
	for _, id := range []string{"", uid} {
		b.UID = id
		_, err := s.ExecuteAttack(NetworkAttack, b, core.ServerMode)
		require.ErrorContains(t, err, "in use")
	}
	require.Len(t, d.dns, 1)
	require.NoError(t, funcs.Recover())
	_, err = s.ExecuteAttack(NetworkAttack, b, core.ServerMode)
	require.NoError(t, err)
	require.NoError(t, funcs.Recover())
	requireResolver(t, hosts, "nameserver 192.0.2.54\n")
}

func TestNetworkDNSRetry(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		s, db, d, hosts := dnsServer(t)
		cmd := dnsCommand("example.test", "192.0.2.53")
		resolver := filepath.Join(filepath.Dir(hosts), "resolv.conf")
		if scheduled {
			cmd.Schedule, cmd.Duration = "@every 1h", "1ms"
			updateResolver := d.setDNS
			d.setDNS = func() error {
				require.NoError(t, updateResolver())
				require.NoError(t, os.Rename(resolver, resolver+".active"))
				return os.Mkdir(resolver, 0700)
			}
		}
		uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
		require.NoError(t, err)
		if scheduled {
			s.Cron.Entries()[0].Job.Run()
			require.Empty(t, s.Cron.Entries())
			_, err = s.ExecuteAttack(NetworkAttack, dnsCommand("", "192.0.2.54"), core.ServerMode)
			require.ErrorContains(t, err, "in use")
			require.NoError(t, os.Remove(resolver))
			require.NoError(t, os.Rename(resolver+".active", resolver))
		} else {
			require.NoError(t, db.Exec("PRAGMA query_only=ON").Error)
			require.Error(t, s.RecoverAttack(uid))
			require.NoError(t, db.Exec("PRAGMA query_only=OFF").Error)
		}
		require.FileExists(t, hosts+".chaosd."+uid)
		require.NoError(t, s.RecoverAttack(uid))
		require.NoFileExists(t, hosts+".chaosd."+uid)
		data, err := os.ReadFile(hosts)
		require.NoError(t, err)
		require.Equal(t, originalHosts, string(data))
		requireResolver(t, hosts, originalResolver)
	}
}

func TestNetworkDNSStatusWrite(t *testing.T) {
	for _, tc := range []struct {
		name, condition string
	}{
		{"intent", "NEW.network_pending = 1"},
		{"success", "NEW.status = 'success'"},
		{"scheduled", "NEW.status = 'scheduled'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, d, hosts := dnsServer(t)
			require.NoError(t, db.Exec(`CREATE TEMP TRIGGER deny_status BEFORE UPDATE ON experiments
				WHEN `+tc.condition+`
				BEGIN SELECT RAISE(ABORT, 'write denied'); END`).Error)
			cmd := dnsCommand("example.test", "192.0.2.53")
			if tc.name == "scheduled" {
				cmd.Schedule, cmd.Duration = "@every 1h", "1m"
			}
			uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
			require.ErrorContains(t, err, "write denied")
			require.Empty(t, s.Cron.Entries())
			if tc.name == "success" {
				require.Len(t, d.dns, 1)
			} else {
				require.Empty(t, d.dns)
			}
			data, err := os.ReadFile(hosts)
			require.NoError(t, err)
			require.Equal(t, originalHosts, string(data))
			require.NoFileExists(t, hosts+".chaosd."+uid)
			requireResolver(t, hosts, originalResolver)
		})
	}
}

func TestNetworkDNSResolverUpdateFailure(t *testing.T) {
	const original = "search local\nnameserver 192.0.2.1\n"
	for _, tc := range []struct{ name, after string }{
		{"cleanup", "search local\nnameserver 192.0.2.53\n"},
		{"truncated", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, d, hosts := dnsServer(t)
			dir := filepath.Dir(hosts)
			target := filepath.Join(dir, "resolver-target")
			resolver := filepath.Join(dir, "resolv.conf")
			require.NoError(t, os.WriteFile(target, []byte(original), 0600))
			require.NoError(t, os.Remove(resolver))
			require.NoError(t, os.Symlink(target, resolver))
			d.setDNS = func() error {
				require.NoError(t, os.WriteFile(resolver, []byte(tc.after), 0600))
				return errors.New("resolver update failed")
			}

			_, err := s.ExecuteAttack(NetworkAttack, dnsCommand("", "192.0.2.53"), core.ServerMode)
			require.ErrorContains(t, err, "resolver update failed")
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, original, string(got))
			owners, err := s.expStore.ActiveDNS(t.Context())
			require.NoError(t, err)
			require.Empty(t, owners)
		})
	}
}

func TestNetworkDNSResolverAlreadyConfigured(t *testing.T) {
	s, _, _, hosts := dnsServer(t)
	uid, err := s.ExecuteAttack(NetworkAttack, dnsCommand("", "192.0.2.1"), core.ServerMode)
	require.NoError(t, err)
	const edited = originalResolver + "search corp\n"
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(hosts), "resolv.conf"), []byte(edited), 0600))
	require.NoError(t, s.RecoverAttack(uid))
	requireResolver(t, hosts, edited)
}

func TestNetworkDNSResolverConflict(t *testing.T) {
	s, _, _, hosts := dnsServer(t)
	uid, err := s.ExecuteAttack(NetworkAttack, dnsCommand("", "192.0.2.53"), core.ServerMode)
	require.NoError(t, err)
	path := filepath.Join(filepath.Dir(hosts), "resolv.conf")
	const applied = "nameserver 192.0.2.53\n"
	const edited = applied + "search corp\n"
	require.NoError(t, os.WriteFile(path, []byte(edited), 0600))
	require.Error(t, s.RecoverAttack(uid))
	requireResolver(t, hosts, edited)

	require.NoError(t, os.WriteFile(path, []byte(applied), 0600))
	require.NoError(t, s.RecoverAttack(uid))
	requireResolver(t, hosts, originalResolver)
}

func TestNetworkDNSResolverRetryAfterStatusFailure(t *testing.T) {
	s, db, d, hosts := dnsServer(t)
	dir := filepath.Dir(hosts)
	resolver := filepath.Join(dir, "resolv.conf")
	require.NoError(t, os.WriteFile(resolver+".chaos.bak", []byte("nameserver 192.0.2.2\n"), 0600))
	d.setDNS = func() error {
		if d.dns[len(d.dns)-1].Enable {
			return errors.New("update failed before writing")
		}
		stale, err := os.ReadFile(resolver + ".chaos.bak")
		require.NoError(t, err)
		return os.WriteFile(resolver, stale, 0600)
	}
	require.NoError(t, db.Exec(`CREATE TEMP TRIGGER deny_outcome BEFORE UPDATE ON experiments
		WHEN OLD.network_pending = 1 BEGIN SELECT RAISE(ABORT, 'write denied'); END`).Error)
	uid, err := s.ExecuteAttack(NetworkAttack, dnsCommand("", "192.0.2.53"), core.ServerMode)
	require.ErrorContains(t, err, "write denied")
	require.NoError(t, db.Exec("DROP TRIGGER deny_outcome").Error)

	const newer = "nameserver 192.0.2.3\n"
	require.NoError(t, os.WriteFile(resolver, []byte(newer), 0600))
	restarted, _ := openNetworkServer(t, filepath.Join(dir, "dns.db"), d)
	require.NoError(t, restarted.RecoverAttack(uid))
	got, err := os.ReadFile(resolver)
	require.NoError(t, err)
	require.Equal(t, newer, string(got))
}
