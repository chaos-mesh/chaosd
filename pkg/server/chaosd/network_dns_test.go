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

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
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
	host := &hostNetwork{resolvConf: resolver}
	d.setDNS = func() error {
		_, err := host.SetDNSServer(t.Context(), d.dns[len(d.dns)-1])
		return err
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
	a, err := s.ExecuteAttack(NetworkAttack, dnsCommand("first.test", ""), core.ServerMode)
	require.NoError(t, err)
	b, err := s.ExecuteAttack(NetworkAttack, dnsCommand("", "192.0.2.53"), core.CommandMode)
	require.NoError(t, err)
	for _, cmd := range []*core.NetworkCommand{dnsCommand("second.test", ""), dnsCommand("", "192.0.2.54"), dnsCommand("both.test", "192.0.2.55")} {
		_, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
		require.ErrorContains(t, err, "in use")
	}
	require.Len(t, d.dns, 1)

	require.NoError(t, s.RecoverAttack(a))
	require.NoError(t, s.RecoverAttack(b))
	data, err := os.ReadFile(hosts)
	require.NoError(t, err)
	require.Equal(t, originalHosts, string(data))
	requireResolver(t, hosts, originalResolver)
}

func TestNetworkDNSRollback(t *testing.T) {
	s, _, d, hosts := dnsServer(t)
	d.setDNS = func() error {
		return errors.New("resolver update failed")
	}
	uid, err := s.ExecuteAttack(NetworkAttack, dnsCommand("example.test", "192.0.2.10"), core.ServerMode)
	require.ErrorContains(t, err, "resolver update failed")
	got, err := os.ReadFile(hosts)
	require.NoError(t, err)
	require.Equal(t, originalHosts, string(got))
	require.NoFileExists(t, hosts+".chaosd."+uid)
}

func TestNetworkDNSRecoveryRetry(t *testing.T) {
	s, _, _, hosts := dnsServer(t)
	uid, err := s.ExecuteAttack(NetworkAttack, dnsCommand("example.test", "192.0.2.10"), core.ServerMode)
	require.NoError(t, err)
	resolver := filepath.Join(filepath.Dir(hosts), "resolv.conf")
	backup := hosts + ".chaosd." + uid

	// Block the resolver write even when tests run as root.
	require.NoError(t, os.Rename(resolver, resolver+".blocked"))
	require.NoError(t, os.Mkdir(resolver, 0700))
	require.ErrorContains(t, s.RecoverAttack(uid), "resolv.conf")
	require.FileExists(t, resolver+".chaos.bak")
	require.FileExists(t, backup)
	got, err := os.ReadFile(hosts)
	require.NoError(t, err)
	require.Contains(t, string(got), "example.test")

	require.NoError(t, os.Remove(resolver))
	require.NoError(t, os.Rename(resolver+".blocked", resolver))
	require.NoError(t, s.RecoverAttack(uid))
	requireResolver(t, hosts, originalResolver)
	got, err = os.ReadFile(hosts)
	require.NoError(t, err)
	require.Equal(t, originalHosts, string(got))
	require.NoFileExists(t, backup)
	require.NoFileExists(t, resolver+".chaos.bak")
}

func TestSetDNSServer(t *testing.T) {
	const original = "# nameserver comment\n  nameserver\t192.0.2.1\nsearch nameserver\nnameserver 192.0.2.2\n"
	const want = "# nameserver comment\nnameserver 2001:db8::1\nsearch nameserver\nnameserver 2001:db8::1\n"
	for _, kind := range []string{"regular", "relative", "absolute"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "resolv.conf")
			target := path
			if kind != "regular" {
				target = filepath.Join(dir, "stub-resolv.conf")
				link := target
				if kind == "relative" {
					link = filepath.Base(target)
				}
				require.NoError(t, os.Symlink(link, path))
			}
			require.NoError(t, os.WriteFile(target, []byte(original), 0600))
			before, err := os.Stat(target)
			require.NoError(t, err)

			h := &hostNetwork{resolvConf: path}
			for _, ip := range []string{"192.0.2.53", "2001:db8::1"} {
				_, err := h.SetDNSServer(t.Context(), &pb.SetDNSServerRequest{Enable: true, DnsServer: ip})
				require.NoError(t, err)
			}
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, want, string(got))
			backup, err := os.ReadFile(path + ".chaos.bak")
			require.NoError(t, err)
			require.Equal(t, original, string(backup))
			during, err := os.Stat(path)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, during))

			for range 2 {
				_, err = h.SetDNSServer(t.Context(), &pb.SetDNSServerRequest{})
				require.NoError(t, err)
			}
			require.NoFileExists(t, path+".chaos.bak")
			got, err = os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, original, string(got))
			after, err := os.Stat(path)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after))
			if kind != "regular" {
				_, err := os.Readlink(path)
				require.NoError(t, err)
			}
		})
	}
}

func TestSetDNSServerMissingNameserver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	const original = "nameservers ignored\noptions rotate"
	require.NoError(t, os.WriteFile(path, []byte(original), 0600))
	h := &hostNetwork{resolvConf: path}
	_, err := h.SetDNSServer(t.Context(), &pb.SetDNSServerRequest{Enable: true, DnsServer: "invalid"})
	require.Error(t, err)
	require.NoFileExists(t, path+".chaos.bak")
	_, err = h.SetDNSServer(t.Context(), &pb.SetDNSServerRequest{Enable: true, DnsServer: "192.0.2.53"})
	require.NoError(t, err)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "nameserver 192.0.2.53\n"+original, string(got))
}
