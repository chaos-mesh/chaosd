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
			return os.WriteFile(resolver, []byte(originalResolver), 0600)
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
