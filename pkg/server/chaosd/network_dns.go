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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

// Use the snapshot as recorded, without applying the defaults of a new attack.
func dnsConfig(exp *core.Experiment) (*core.NetworkCommand, error) {
	config, err := exp.GetRequestCommand()
	if err != nil {
		return nil, err
	}
	cmd := config.(*core.NetworkCommand)
	if !cmd.NeedApplyEtcHosts() && !cmd.NeedApplyDNSServer() {
		// v1.0 serialized the Go field names.
		var legacy struct{ DNSServer, DNSHost, DNSIP string }
		if err := json.Unmarshal([]byte(exp.RecoverCommand), &legacy); err != nil {
			return nil, err
		}
		cmd.DNSServer, cmd.DNSDomainName, cmd.DNSIp = legacy.DNSServer, legacy.DNSHost, legacy.DNSIP
	}
	return cmd, nil
}

// Each backup represents a whole file, so ownership lasts until recovery
// commits. A hosts-only mapping and a resolver-only change can coexist.
func (s *Server) checkDNSOwners(cmd *core.NetworkCommand) error {
	owners, err := s.expStore.ActiveDNS(context.Background())
	if err != nil {
		return err
	}
	for _, owner := range owners {
		active, err := dnsConfig(owner)
		if err != nil {
			return err
		}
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
	lock, err := s.lockNetworkRules()
	if err != nil {
		return err
	}
	defer lock.Close()
	exp, err := s.networkReservation(env)
	if err != nil {
		return err
	}
	if err := s.checkDNSOwners(cmd); err != nil {
		return err
	}

	// Keep the original in place until both the backup and recovery intent exist.
	backup := n.hostsPath + ".chaosd." + exp.Uid
	if cmd.NeedApplyEtcHosts() {
		if err := os.Link(n.hostsPath, backup); err != nil {
			return err
		}
	}
	ctx := context.Background()
	exp.NetworkRun, exp.NetworkPending = env.runUID, true
	if err := s.expStore.SaveNetwork(ctx, exp, nil); err != nil {
		if cmd.NeedApplyEtcHosts() {
			return errors.Join(err, os.Remove(backup))
		}
		return err
	}

	hostsChanged, resolverChanged := false, false
	if cmd.NeedApplyEtcHosts() {
		err = n.writeHosts(cmd, backup)
		hostsChanged = err == nil
	}
	if err == nil && cmd.NeedApplyDNSServer() {
		err = s.updateDNSServer(cmd)
		resolverChanged = err == nil
	}
	if err == nil {
		exp.NetworkPending = false
		if env.runUID == "" {
			exp.Status = core.Success
		}
		err = s.expStore.SaveNetwork(ctx, exp, nil)
		if err == nil {
			return nil
		}
	}

	// Compensate only completed steps. A retry must never restore a resolver
	// that this experiment did not change.
	undo := *cmd
	if !resolverChanged {
		undo.DNSServer = ""
	}
	var rollbackErr error
	if hostsChanged || resolverChanged {
		rollbackErr = n.restoreDNSFiles(s, &undo, backup)
	}
	exp.NetworkPending = rollbackErr != nil
	if rollbackErr != nil {
		exp.RecoverCommand = undo.RecoverData()
		err = errors.Join(err, fmt.Errorf("DNS rollback failed (%w), retry recovery with UID %s", rollbackErr, exp.Uid))
	} else {
		exp.NetworkRun = ""
	}
	if env.runUID == "" || rollbackErr != nil {
		exp.Status, exp.Message = core.Error, err.Error()
	}
	saveErr := s.expStore.SaveNetwork(ctx, exp, nil)
	if env.runUID != "" && (rollbackErr != nil || saveErr != nil) {
		err = errors.Join(err, s.Cron.Remove(exp.ID))
	}
	if saveErr != nil {
		return errors.Join(err, fmt.Errorf("retry recovery with UID %s: %w", exp.Uid, saveErr))
	}
	if rollbackErr == nil && cmd.NeedApplyEtcHosts() {
		return errors.Join(err, os.Remove(backup))
	}
	return err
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
		err = f.Chmod(info.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), n.hostsPath)
}

func (n networkAttack) restoreDNSFiles(s *Server, cmd *core.NetworkCommand, backup string) error {
	if cmd.NeedApplyEtcHosts() {
		// Restore through a second link. Even if the next step or SQLite
		// fails, the original backup remains available to retry.
		tmp := backup + ".restore"
		if err := os.Link(backup, tmp); err != nil {
			return err
		}
		defer os.Remove(tmp)
		if err := os.Rename(tmp, n.hostsPath); err != nil {
			return err
		}
	}
	if cmd.NeedApplyDNSServer() {
		return s.recoverDNSServer(cmd)
	}
	return nil
}

func (n networkAttack) restoreDNS(s *Server, exp *core.Experiment) error {
	cmd, err := dnsConfig(exp)
	if err != nil {
		return err
	}
	backup := n.hostsPath + ".chaosd." + exp.Uid
	if err := n.restoreDNSFiles(s, cmd, backup); err != nil {
		return err
	}
	done := *exp
	done.NetworkPending, done.NetworkRun, done.Message = false, "", ""
	if done.Status != core.Scheduled {
		done.Status = core.Destroyed
	}
	if err := s.expStore.SaveNetwork(context.Background(), &done, nil); err != nil {
		return err
	}
	if cmd.NeedApplyEtcHosts() {
		return os.Remove(backup)
	}
	return nil
}
