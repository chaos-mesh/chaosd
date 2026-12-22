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
	"os"
	"path/filepath"
	"strings"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

// A hosts-only mapping and a resolver-only change touch separate files and can coexist.
func (s *Server) checkDNSOwners(cmd *core.NetworkCommand, selfUID string) error {
	owners, err := s.expStore.ActiveDNS(context.Background())
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if owner.Uid == selfUID {
			continue
		}
		config, err := owner.GetRequestCommand()
		if err != nil {
			return err
		}
		active := config.(*core.NetworkCommand)
		if cmd.NeedApplyEtcHosts() && active.NeedApplyEtcHosts() {
			return core.ErrAttackConfigValidation.New("hosts file is already in use by experiment %s", owner.Uid)
		}
		if cmd.NeedApplyDNSServer() && active.NeedApplyDNSServer() {
			return core.ErrAttackConfigValidation.New("DNS resolver is already in use by experiment %s", owner.Uid)
		}
	}
	return nil
}

func (n networkAttack) applyDNS(cmd *core.NetworkCommand, env Environment) error {
	s := env.Chaos
	s.networkMu.Lock()
	defer s.networkMu.Unlock()

	if err := s.checkDNSOwners(cmd, env.AttackUid); err != nil {
		return err
	}

	backup := n.hostsPath + ".chaosd." + env.AttackUid
	hostsChanged := false
	if cmd.NeedApplyEtcHosts() {
		if err := os.Link(n.hostsPath, backup); err != nil {
			return err
		}
		if err := n.writeHosts(cmd, backup); err != nil {
			_ = os.Remove(backup)
			return err
		}
		hostsChanged = true
	}

	if cmd.NeedApplyDNSServer() {
		if err := s.updateDNSServer(cmd); err != nil {
			if hostsChanged {
				_ = os.Rename(backup, n.hostsPath)
			}
			return err
		}
	}
	return nil
}

func (n networkAttack) recoverDNS(cmd *core.NetworkCommand, env Environment) error {
	s := env.Chaos
	s.networkMu.Lock()
	defer s.networkMu.Unlock()

	// Resolver recovery is idempotent. Keep the hosts backup until it succeeds.
	if cmd.NeedApplyDNSServer() {
		if err := s.recoverDNSServer(cmd); err != nil {
			return err
		}
	}
	if cmd.NeedApplyEtcHosts() {
		return os.Rename(n.hostsPath+".chaosd."+env.AttackUid, n.hostsPath)
	}
	return nil
}

func (n networkAttack) writeHosts(cmd *core.NetworkCommand, backup string) error {
	content, err := os.ReadFile(backup)
	if err != nil {
		return err
	}
	info, err := os.Stat(backup)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(n.hostsPath), ".chaosd-hosts-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(mapHosts(content, cmd.DNSDomainName, cmd.DNSIp)); err == nil {
		err = setHostsPermissions(f, info)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), n.hostsPath)
}

func (h *hostNetwork) SetDNSServer(_ context.Context, req *pb.SetDNSServerRequest) (*emptypb.Empty, error) {
	backup := h.resolvConf + ".chaos.bak"
	if !req.Enable {
		original, err := os.ReadFile(backup)
		if errors.Is(err, os.ErrNotExist) {
			return &emptypb.Empty{}, nil
		}
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(h.resolvConf, original, 0644); err != nil {
			return nil, err
		}
		if err := os.Remove(backup); err != nil {
			return nil, err
		}
		return &emptypb.Empty{}, nil
	}

	if net.ParseIP(req.DnsServer) == nil {
		return nil, errors.New("invalid DNS server address")
	}
	content, err := os.ReadFile(h.resolvConf)
	if err != nil {
		return nil, err
	}
	if err := backupResolver(backup, content); err != nil {
		return nil, err
	}

	line := "nameserver " + req.DnsServer
	lines := strings.Split(string(content), "\n")
	replaced := false
	for i, current := range lines {
		if fields := strings.Fields(current); len(fields) > 0 && fields[0] == "nameserver" {
			lines[i] = line
			replaced = true
		}
	}
	if !replaced {
		lines = append([]string{line}, lines...)
	}
	// Follow host symlinks and keep the inode for bind-mounted resolv.conf.
	if err := os.WriteFile(h.resolvConf, []byte(strings.Join(lines, "\n")), 0644); err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

func backupResolver(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err := errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}
