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
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestMapHosts(t *testing.T) {
	const original = "# db.test is a comment\n" +
		"127.0.0.1  localhost # db.test\n" +
		"192.0.2.1 api.db.test dbXtest\n" +
		"  192.0.2.2   db.test\talias1 alias2 # keep these\n" +
		"2001:db8::1\talias3 DB.TEST\n" +
		"192.0.2.3 db.test # keep comment\n" +
		"::1 localhost"
	const want = "# db.test is a comment\n" +
		"127.0.0.1  localhost # db.test\n" +
		"192.0.2.1 api.db.test dbXtest\n" +
		"192.0.2.2\talias1 alias2 # keep these\n" +
		"2001:db8::1\talias3\n" +
		"# keep comment\n" +
		"::1 localhost\n" +
		"2001:db8::2\tdb.test\n"
	got := mapHosts([]byte(original), "db.test", "2001:db8::2")
	require.Equal(t, want, string(got))
	require.Equal(t, want, string(mapHosts(got, "db.test", "2001:db8::2")))
	require.Equal(t, "# no newline\n192.0.2.3\tdb.test\n",
		string(mapHosts([]byte("# no newline"), "db.test", "192.0.2.3")))
}

func TestNetworkDNSHostsPermissions(t *testing.T) {
	s, _, _, hosts := dnsServer(t)
	info, err := os.Stat(hosts)
	require.NoError(t, err)
	original := info.Sys().(*syscall.Stat_t)
	groups, err := os.Getgroups()
	require.NoError(t, err)
	if os.Geteuid() == 0 {
		groups = append(groups, 65534)
	}
	i := slices.IndexFunc(groups, func(gid int) bool { return gid != int(original.Gid) })
	if i < 0 {
		t.Skip("no alternative group for the hosts fixture")
	}
	require.NoError(t, os.Chown(hosts, -1, groups[i]))
	require.NoError(t, os.Chmod(hosts, 0640))
	_, err = s.ExecuteAttack(NetworkAttack, dnsCommand("a.test", ""), core.ServerMode)
	require.NoError(t, err)
	mapped, err := os.Stat(hosts)
	require.NoError(t, err)
	require.Equal(t, original.Uid, mapped.Sys().(*syscall.Stat_t).Uid)
	require.Equal(t, groups[i], int(mapped.Sys().(*syscall.Stat_t).Gid))
	require.Equal(t, os.FileMode(0640), mapped.Mode().Perm())
}

func TestNetworkDNSHostsLinks(t *testing.T) {
	s, _, _, hosts := dnsServer(t)
	cmd := dnsCommand("a.test", "")
	cmd.UID = "12345678-1234-4abc-8000-000000000001"
	backup := hosts + ".chaosd." + cmd.UID
	require.NoError(t, os.Link(hosts, backup))
	uid, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
	require.NoError(t, err)
	data, err := os.ReadFile(hosts)
	require.NoError(t, err)
	require.Contains(t, string(data), "192.0.2.1\ta.test\n")
	require.NoError(t, os.Link(backup, backup+".restore"))
	require.NoError(t, s.RecoverAttack(uid))
	data, err = os.ReadFile(hosts)
	require.NoError(t, err)
	require.Equal(t, originalHosts, string(data))
	require.NoFileExists(t, backup+".restore")
}

func TestNetworkDNSHostsLinkConflict(t *testing.T) {
	for _, kind := range []string{"regular", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _, hosts := dnsServer(t)
			cmd := dnsCommand("a.test", "")
			cmd.UID = "12345678-1234-4abc-8000-000000000001"
			backup := hosts + ".chaosd." + cmd.UID
			if kind == "regular" {
				require.NoError(t, os.WriteFile(backup, []byte("unrelated"), 0600))
			} else {
				require.NoError(t, os.Symlink(hosts, backup))
			}
			_, err := s.ExecuteAttack(NetworkAttack, cmd, core.ServerMode)
			require.Error(t, err)
			if kind == "regular" {
				data, err := os.ReadFile(backup)
				require.NoError(t, err)
				require.Equal(t, "unrelated", string(data))
			} else {
				target, err := os.Readlink(backup)
				require.NoError(t, err)
				require.Equal(t, hosts, target)
			}
		})
	}
}
