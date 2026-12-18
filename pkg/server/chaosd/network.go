// Copyright 2020 Chaos Mesh Authors.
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
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/go-logr/zapr"

	"github.com/chaos-mesh/chaos-mesh/pkg/bpm"
	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	perrors "github.com/pingcap/errors"
	"github.com/pingcap/log"
	"github.com/shirou/gopsutil/v4/process"
	"go.uber.org/zap"
	"golang.org/x/sys/unix"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type networkAttack struct{ hostsPath string }

var NetworkAttack AttackType = networkAttack{hostsPath: "/etc/hosts"}

func (n networkAttack) Attack(options core.AttackConfig, env Environment) error {
	attack := options.(*core.NetworkCommand)

	switch attack.Action {
	case core.NetworkDNSAction:
		return n.applyDNS(attack, env)

	case core.NetworkPortOccupiedAction:
		return env.Chaos.applyPortOccupied(attack)

	case core.NetworkDelayAction, core.NetworkLossAction, core.NetworkCorruptAction, core.NetworkDuplicateAction, core.NetworkBandwidthAction, core.NetworkPartitionAction:
		return env.Chaos.applyNetworkRules(attack, env)

	case core.NetworkNICDownAction:
		duration, err := attack.NICDownDuration()
		if err != nil {
			return err
		}
		if err := env.Chaos.getNICIP(attack); err != nil {
			return perrors.WithStack(err)
		}

		if duration == "-1" {
			return perrors.WithStack(exec.Command("ifconfig", attack.Device, "down").Run())
		}

		// Run the timed operation in a separate session so Ctrl+C in Chaosd's
		// foreground process group cannot interrupt the wait or restoration.
		const script = `ifconfig "$1" down && sleep "${@:3}" && ifconfig "$1" "$2" up`
		args := []string{"-c", script, "network-down", attack.Device, attack.IPAddress}
		args = append(args, strings.Fields(duration)...)
		cmd := exec.Command("bash", args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		return perrors.WithStack(cmd.Run())
	case core.NetworkFloodAction:
		return env.Chaos.applyFlood(attack)
	}

	return nil
}

func ipsetName(attack *core.NetworkCommand, uid string) string {
	if !attack.NeedApplyIPSet() {
		return ""
	}
	// Hash the full UID as stored. Reserve three of ipset's 31 bytes for
	// the daemon's "old" suffix when it swaps a set into place.
	sum := sha256.Sum256([]byte(uid))
	return "chaos-" + base64.RawURLEncoding.EncodeToString(sum[:16])
}

// Use separate open file descriptions so the same lock covers HTTP requests,
// cron jobs and CLI processes sharing the database beside the executable.
func (s *Server) lockNetworkRules() (*os.File, error) {
	f, err := os.OpenFile(s.ruleLockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

type networkRules struct {
	chains []*pb.Chain
	tcs    []*pb.Tc
}

// Read the rows once under the lock. Search returns newest first, but replay
// must preserve insertion order, including an ACCEPT before its DROP.
type storedRules struct {
	chains core.IptablesRuleList
	tcs    core.TCRuleList
}

func (s *Server) savedRules() (storedRules, error) {
	tcs, err := s.tcRule.List(context.Background())
	if err != nil {
		return storedRules{}, err
	}
	chains, err := s.iptablesRule.List(context.Background())
	if err != nil {
		return storedRules{}, err
	}
	slices.SortFunc(tcs, func(a, b *core.TCRule) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(chains, func(a, b *core.IptablesRule) int { return cmp.Compare(a.ID, b.ID) })
	return storedRules{chains, tcs}, nil
}

func (s *Server) replayRules(rows storedRules, exclude string) (networkRules, error) {
	if exclude != "" {
		rows.chains = slices.DeleteFunc(slices.Clone(rows.chains), func(r *core.IptablesRule) bool { return r.Experiment == exclude })
		rows.tcs = slices.DeleteFunc(slices.Clone(rows.tcs), func(r *core.TCRule) bool { return r.Experiment == exclude })
	}
	tcs, err := rows.tcs.ToTCs()
	if err != nil {
		return networkRules{}, err
	}
	if err := validateTCDevices(tcs); err != nil {
		return networkRules{}, err
	}
	// Only use an old command when it accounts for every stored chain.
	legacy := make(map[string]core.IptablesRuleList)
	for _, rule := range rows.chains {
		if rule.Target == "" {
			legacy[rule.Experiment] = append(legacy[rule.Experiment], rule)
		}
	}
	for uid, rules := range legacy {
		if err := s.restoreLegacyChains(uid, rules); err != nil {
			return networkRules{}, perrors.Annotatef(err, "cannot reconstruct iptables rules for experiment %s", uid)
		}
	}
	return networkRules{rows.chains.ToChains(), tcs}, nil
}

func (s *Server) applyNetworkRules(attack *core.NetworkCommand, env Environment) error {
	// Resolving hostnames must not block recovery of other experiments.
	uid := env.AttackUid
	name := ipsetName(attack, uid)
	var ipset *pb.IPSet
	var added []*pb.Chain
	var newTC *pb.Tc
	var err error
	if name != "" {
		ipset, err = attack.ToIPSet(name)
		if err != nil {
			return err
		}
	}
	if attack.NeedAdditionalChains() {
		added, err = attack.AdditionalChain(name, attack.Device, uid)
		if err != nil {
			return err
		}
	}
	if attack.NeedApplyTC() {
		newTC, err = attack.ToTC(name)
		if err != nil {
			return perrors.WithStack(err)
		}
	}
	change, err := newNetworkRules(attack, uid, ipset, added, newTC)
	if err != nil {
		return err
	}

	lock, err := s.lockNetworkRules()
	if err != nil {
		return err
	}
	defer lock.Close()

	exp, err := s.expStore.FindByUid(context.Background(), uid)
	if err != nil {
		return err
	}
	expected := core.Created
	if env.runUID != "" {
		expected = core.Scheduled
	}
	// A queued run can outlive cancellation or a failed recovery.
	if exp.ID != env.experimentID || exp.Status != expected || exp.NetworkPending || exp.NetworkRun != "" {
		return fmt.Errorf("experiment %s is no longer available for injection", uid)
	}
	rows, err := s.savedRules()
	if err != nil {
		return err
	}
	before, err := s.replayRules(rows, "")
	if err != nil {
		return err
	}
	after := networkRules{append(before.chains, added...), before.tcs}
	if newTC != nil {
		after.tcs = append(after.tcs, newTC)
	}
	if err := validateTCDevices(after.tcs); err != nil {
		return err
	}
	exp.NetworkRun = env.runUID
	return s.changeNetworkRules(exp, ruleChange{before: before, after: after, delta: change, ipset: ipset})
}

// Replacing iptables chains also clears the filters installed by SetTcs.
func (s *Server) replaceNetworkRules(chains []*pb.Chain, tcs []*pb.Tc) error {
	ctx := context.Background()
	if _, err := s.svr.SetIptablesChains(ctx, &pb.IptablesChainsRequest{Chains: chains}); err != nil {
		return perrors.WithStack(err)
	}
	if _, err := s.svr.SetTcs(ctx, &pb.TcsRequest{Tcs: tcs}); err != nil {
		return perrors.WithStack(err)
	}
	return nil
}

func (s *Server) restoreLegacyChains(uid string, rows core.IptablesRuleList) error {
	exp, err := s.expStore.FindByUid(context.Background(), uid)
	if err != nil {
		return err
	}
	config, err := exp.GetRequestCommand()
	if err != nil {
		return err
	}
	cmd, ok := config.(*core.NetworkCommand)
	if !ok || !cmd.NeedAdditionalChains() || cmd.Device == "" {
		return errors.New("missing network configuration")
	}
	// Chains without a saved target predate full-UID set names.
	var ipset string
	if cmd.NeedApplyIPSet() {
		ipset = fmt.Sprintf("chaos-%.16s", uid)
	}
	chains, err := cmd.AdditionalChain(ipset, cmd.Device, uid)
	if err != nil {
		return err
	}
	if len(chains) != len(rows) {
		return errors.New("incomplete chain list")
	}
	for i, ch := range chains {
		r := rows[i]
		if r.Name != ch.Name || r.Direction != ch.Direction.String() || r.Protocol != ch.Protocol || r.IPSets != ipset {
			return errors.New("chain does not match saved configuration")
		}
		r.Target, r.Device, r.TCPFlags = ch.Target, ch.Device, ch.TcpFlags
	}
	return nil
}

func newNetworkRules(attack *core.NetworkCommand, uid string, ipset *pb.IPSet, newChains []*pb.Chain, newTC *pb.Tc) (*core.NetworkRuleChange, error) {
	change := &core.NetworkRuleChange{}
	if ipset != nil {
		change.IPSet = &core.IPSetRule{
			Name:       ipset.Name,
			Cidrs:      strings.Join(ipset.Cidrs, ","),
			Experiment: uid,
		}
	}
	for _, newChain := range newChains {
		change.Chains = append(change.Chains, &core.IptablesRule{
			Name:       newChain.Name,
			IPSets:     strings.Join(newChain.Ipsets, ","),
			Direction:  pb.Chain_Direction_name[int32(newChain.Direction)],
			Protocol:   newChain.Protocol,
			Target:     newChain.Target,
			Device:     newChain.Device,
			TCPFlags:   newChain.TcpFlags,
			Experiment: uid,
		})
	}

	if newTC != nil {
		var err error
		change.TC, err = newTCRule(attack, newTC, uid)
		if err != nil {
			return nil, err
		}
	}
	return change, nil
}

func validateTCDevices(tcs []*pb.Tc) error {
	// The daemon reuses TC-TABLES-0 on every device with filters,
	// but iptables chains share a namespace. Reject collisions before flushing.
	var filtered *pb.Tc
	for _, tc := range tcs {
		if tc.Ipset == "" && tc.Protocol == "" && tc.SourcePort == "" && tc.EgressPort == "" {
			continue
		}
		if filtered != nil && filtered.Device != tc.Device {
			return perrors.Errorf("cannot combine filtered traffic control on %q and %q", filtered.Device, tc.Device)
		}
		filtered = tc
	}
	return nil
}

func newTCRule(attack *core.NetworkCommand, newTC *pb.Tc, uid string) (*core.TCRule, error) {
	tc := &core.TcParameter{
		Device: attack.Device,
	}
	switch attack.Action {
	case core.NetworkDelayAction:
		tc.Delay = &core.DelaySpec{
			Latency:     attack.Latency,
			Correlation: attack.Correlation,
			Jitter:      attack.Jitter,
		}
	case core.NetworkLossAction:
		tc.Loss = &core.LossSpec{
			Loss:        attack.Percent,
			Correlation: attack.Correlation,
		}
	case core.NetworkCorruptAction:
		tc.Corrupt = &core.CorruptSpec{
			Corrupt:     attack.Percent,
			Correlation: attack.Correlation,
		}
	case core.NetworkDuplicateAction:
		tc.Duplicate = &core.DuplicateSpec{
			Duplicate:   attack.Percent,
			Correlation: attack.Correlation,
		}
	case core.NetworkBandwidthAction:
		tc.Bandwidth = &core.BandwidthSpec{
			Rate:     attack.Rate,
			Limit:    attack.Limit,
			Buffer:   attack.Buffer,
			Peakrate: attack.Peakrate,
			Minburst: attack.Minburst,
		}
	default:
		return nil, perrors.Errorf("network %s attack not supported", attack.Action)
	}

	tcString, err := json.Marshal(tc)
	if err != nil {
		return nil, perrors.WithStack(err)
	}

	return &core.TCRule{
		Type:       pb.Tc_Type_name[int32(newTC.Type)],
		Device:     attack.Device,
		TC:         string(tcString),
		IPSet:      newTC.Ipset,
		Protocal:   newTC.Protocol,
		SourcePort: newTC.SourcePort,
		EgressPort: newTC.EgressPort,
		Experiment: uid,
	}, nil
}

func (n networkAttack) applyDNS(attack *core.NetworkCommand, env Environment) error {
	var err error
	hosts := attack.NeedApplyEtcHosts()
	if hosts {
		// Linking fails if an earlier run still owns the backup.
		backup := n.hostsPath + ".chaosd." + env.AttackUid
		if err := os.Link(n.hostsPath, backup); err != nil {
			return err
		}
		if err := os.Remove(n.hostsPath); err != nil {
			return errors.Join(err, os.Remove(backup))
		}
		err = n.writeEtcHosts(attack, backup)
	}
	if err == nil && attack.NeedApplyDNSServer() {
		err = env.Chaos.updateDNSServer(attack)
	}
	if err == nil || !hosts {
		return err
	}

	if restoreErr := n.recoverEtcHosts(env.AttackUid); restoreErr != nil {
		// Keep the UID reserved for manual recovery and stop further runs.
		err = errors.Join(err, fmt.Errorf("could not restore hosts (%w), retry recovery with UID %s", restoreErr, env.AttackUid))
		if env.runUID != "" {
			err = errors.Join(err, env.Chaos.Cron.Remove(env.experimentID))
		}
		exp := &core.Experiment{ID: env.experimentID, Status: core.Error, Message: err.Error(), NetworkPending: true}
		err = errors.Join(err, env.Chaos.expStore.SaveNetwork(context.Background(), exp, nil))
	}
	return err
}

func (n networkAttack) writeEtcHosts(attack *core.NetworkCommand, backup string) error {
	fd, err := os.OpenFile(n.hostsPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if err != nil {
		return perrors.WithStack(err)
	}
	defer func() {
		if err := fd.Close(); err != nil {
			log.Error("Error closing file: %s\n", zap.Error(err))
		}
	}()

	fileBytes, err := os.ReadFile(backup) // #nosec
	if err != nil {
		return perrors.WithStack(err)
	}

	lines := strings.Split(string(fileBytes), "\n")

	// Filter out the line of the hostname in /etc/hosts
	// example:
	// 10.86.33.102    qunarzz.com     q.qunarzz.com   common.qunarzz.com
	// 127.0.0.1       localhost
	needle := "^(\\d{1,3})(\\.\\d{1,3}){3}.*\\b" + attack.DNSDomainName + "\\b.*"
	re, err := regexp.Compile(needle)
	if err != nil {
		return perrors.WithStack(err)
	}

	// match IP address, eg: 127.0.0.1
	reIP, err := regexp.Compile(`^(\d{1,3})(\.\d{1,3}){3}`)
	if err != nil {
		return perrors.WithStack(err)
	}

	w := bufio.NewWriter(fd)

	newFlag := true
	// if match one line, then replace it.
	for _, line := range lines {
		match := re.MatchString(line)
		if match {
			line = reIP.ReplaceAllString(line, attack.DNSIp)
			newFlag = false
		}
		line = line + "\n"
		_, err := w.WriteString(line)
		if err != nil {
			return perrors.WithStack(err)
		}
	}
	// if not match any, then add a new line.
	if newFlag {
		_, err := w.WriteString(attack.DNSIp + "\t" + attack.DNSDomainName + "\n")
		if err != nil {
			return perrors.WithStack(err)
		}
	}

	err = w.Flush()
	if err != nil {
		return perrors.WithStack(err)
	}
	err = fd.Sync()
	if err != nil {
		return perrors.WithStack(err)
	}
	return nil
}

func (s *Server) applyFlood(attack *core.NetworkCommand) error {
	seconds, err := attack.IperfDuration()
	if err != nil {
		return err
	}
	cmd := bpm.DefaultProcessBuilder("bash", "-c", fmt.Sprintf("iperf -u -c %s -t %s -p %s -P %d -b %s", attack.IPAddress, seconds, attack.Port, attack.Parallel, attack.Rate)).
		Build(context.Background())

	// Build will set SysProcAttr.Pdeathsig = syscall.SIGTERM, and so iperf will exit while chaosd exit
	// so reset it here
	cmd.SysProcAttr = &syscall.SysProcAttr{}

	zapLogger, err := zap.NewDevelopment()
	if err != nil {
		return err
	}
	logger := zapr.NewLogger(zapLogger)
	backgroundProcessManager := bpm.StartBackgroundProcessManager(nil, logger)
	_, err = backgroundProcessManager.StartProcess(context.Background(), cmd)
	if err != nil {
		return err
	}

	attack.IperfPid = int32(cmd.Process.Pid)
	log.Info("Start iperf process successfully", zap.String("command", cmd.String()), zap.Int32("Pid", attack.IperfPid))

	return nil
}

func (n networkAttack) Recover(exp core.Experiment, env Environment) error {
	config, err := exp.GetRequestCommand()
	if err != nil {
		return err
	}
	attack := config.(*core.NetworkCommand)

	switch attack.Action {
	case core.NetworkDNSAction:
		// A failed DNS update left only the hosts backup to restore.
		if exp.NetworkPending {
			return n.recoverEtcHosts(env.AttackUid)
		}
		// v1.0 serialized the Go field names. Read those only for recovery,
		// without applying defaults to either snapshot format.
		if !attack.NeedApplyEtcHosts() && !attack.NeedApplyDNSServer() {
			var legacy struct{ DNSServer, DNSHost, DNSIP string }
			if err := json.Unmarshal([]byte(exp.RecoverCommand), &legacy); err != nil {
				return err
			}
			attack.DNSServer, attack.DNSDomainName, attack.DNSIp = legacy.DNSServer, legacy.DNSHost, legacy.DNSIP
		}
		if attack.NeedApplyEtcHosts() {
			if err := n.recoverEtcHosts(env.AttackUid); err != nil {
				return perrors.WithStack(err)
			}
		}
		if attack.NeedApplyDNSServer() {
			return env.Chaos.recoverDNSServer(attack)
		}
	case core.NetworkPortOccupiedAction:
		return env.Chaos.recoverPortOccupied(attack, env.AttackUid)
	case core.NetworkDelayAction, core.NetworkLossAction, core.NetworkCorruptAction, core.NetworkDuplicateAction, core.NetworkPartitionAction, core.NetworkBandwidthAction:
		return env.Chaos.recoverNetworkRules(&exp, env.runUID)
	case core.NetworkNICDownAction:
		return env.Chaos.recoverNICDown(attack)
	case core.NetworkFloodAction:
		return env.Chaos.recoverFlood(attack)
	}
	return nil
}

func (s *Server) recoverNetworkRules(request *core.Experiment, runUID string) (err error) {
	lock, err := s.lockNetworkRules()
	if err != nil {
		return err
	}
	defer lock.Close()

	ctx := context.Background()
	exp, err := s.expStore.FindByUid(ctx, request.Uid)
	if err != nil {
		return err
	}
	// An old timer or a concurrent retry must not remove a newer run's rules.
	if exp.ID != request.ID || (runUID != "" && exp.NetworkRun != runUID) {
		return nil
	}
	if runUID != "" {
		// Even successful compensation leaves the run active. Record a retryable
		// error before releasing the lock, including failures before replay.
		defer func() {
			if err != nil {
				exp.Status, exp.Message, exp.NetworkPending = core.Error, err.Error(), true
				err = errors.Join(err, s.expStore.SaveNetwork(ctx, exp, nil))
			}
		}()
	} else {
		// A rule change records its intent under this lock before touching
		// the host. A reservation alone can be canceled without replaying rules.
		if exp.Status == core.Created && !exp.NetworkPending && exp.NetworkRun == "" {
			exp.Status = core.Destroyed
			return s.expStore.SaveNetwork(ctx, exp, nil)
		}
		scheduled := exp.Status == core.Scheduled
		if scheduled {
			if err := s.Cron.Remove(exp.ID); err != nil {
				return err
			}
		}
		if !exp.NetworkPending && (scheduled || exp.Status == core.Destroyed) {
			// Canceling a schedule leaves its current timer in charge. A missed
			// or failed timer can leave live rules even if no error could be saved.
			waiting, err := s.awaitingNetworkTimer(exp)
			if err != nil {
				return err
			}
			if exp.NetworkRun == "" || waiting {
				if !scheduled {
					return nil
				}
				exp.Status = core.Destroyed
				return s.expStore.SaveNetwork(ctx, exp, nil)
			}
		} else if !exp.NetworkPending && exp.Status != core.Success && !canRetryNetworkRollback(exp) {
			return fmt.Errorf("can not recover %s experiment", exp.Status)
		}
		if scheduled {
			// A retry after an interrupted run terminates the canceled schedule.
			exp.Status = core.Error
		}
	}

	rows, err := s.savedRules()
	if err != nil {
		return err
	}
	after, err := s.replayRules(rows, exp.Uid)
	if err != nil {
		return err
	}
	// The retiring experiment alone may have incomplete legacy rows. In
	// that case protect the remaining rules without inventing the old ones.
	before, snapshotErr := s.replayRules(rows, "")
	if snapshotErr != nil {
		before = after
	}
	return s.changeNetworkRules(exp, ruleChange{before: before, after: after, snapshotErr: snapshotErr,
		delta: &core.NetworkRuleChange{Remove: true}})
}

func (s *Server) awaitingNetworkTimer(exp *core.Experiment) (bool, error) {
	if exp.NetworkRun == "" {
		return false, nil
	}
	run, err := s.ExpRun.LatestRun(context.Background(), exp.ID)
	if err != nil || run == nil || run.UID != exp.NetworkRun || run.Status != core.RunStarted {
		return false, err
	}
	cmd, err := exp.GetRequestCommand()
	if err != nil {
		return false, err
	}
	duration, err := cmd.ScheduleDuration()
	return duration != nil && time.Now().Before(run.StartAt.Add(*duration)), err
}

type ruleChange struct {
	before, after networkRules
	snapshotErr   error
	delta         *core.NetworkRuleChange
	ipset         *pb.IPSet
}

// changeNetworkRules runs under the shared lock. The first short transaction
// leaves a retry path even if every write after the first daemon call fails.
func (s *Server) changeNetworkRules(exp *core.Experiment, change ruleChange) error {
	ctx := context.Background()
	intent := *exp
	intent.NetworkPending = true
	if err := s.expStore.SaveNetwork(ctx, &intent, nil); err != nil {
		return err
	}

	if change.ipset != nil {
		if _, err := s.svr.FlushIPSets(ctx, &pb.IPSetsRequest{Ipsets: []*pb.IPSet{change.ipset}}); err != nil {
			// No shared iptables or TC rules have changed yet.
			return s.failedNetworkChange(exp, err, nil)
		}
	}
	err := s.replaceNetworkRules(change.after.chains, change.after.tcs)
	if err == nil {
		done := *exp
		done.NetworkPending, done.Message = false, ""
		if change.delta.Remove {
			done.NetworkRun = ""
			if done.Status != core.Scheduled {
				done.Status = core.Destroyed
			}
		} else if done.NetworkRun == "" {
			done.Status = core.Success
		}
		err = s.expStore.SaveNetwork(ctx, &done, change.delta)
		if err == nil {
			return nil
		}
	}

	rollbackErr := errors.Join(change.snapshotErr, s.replaceNetworkRules(change.before.chains, change.before.tcs))
	if rollbackErr != nil {
		err = fmt.Errorf("%w, network rollback failed: %w. Retry recovery for experiment %s", err, rollbackErr, exp.Uid)
	}
	if change.delta.Remove && exp.NetworkRun != "" {
		// The run remains recoverable through its durable intent. The timer
		// also records the error on the schedule before releasing the lock.
		return err
	}
	return s.failedNetworkChange(exp, err, rollbackErr)
}

func (s *Server) failedNetworkChange(exp *core.Experiment, cause, rollbackErr error) error {
	scheduled := exp.NetworkRun != ""
	if rollbackErr != nil {
		exp.NetworkPending = true
	} else {
		exp.NetworkRun = ""
	}
	if rollbackErr != nil || exp.Status == core.Created {
		exp.Status, exp.Message = core.Error, cause.Error()
	}
	saveErr := s.expStore.SaveNetwork(context.Background(), exp, nil)
	if saveErr != nil {
		cause = errors.Join(cause, fmt.Errorf("retry recovery for experiment %s: %w", exp.Uid, saveErr))
	}
	if scheduled && (rollbackErr != nil || saveErr != nil) {
		return errors.Join(cause, s.Cron.Remove(exp.ID))
	}
	return cause
}

func (s *Server) updateDNSServer(attack *core.NetworkCommand) error {
	if _, err := s.svr.SetDNSServer(context.Background(), &pb.SetDNSServerRequest{
		DnsServer: attack.DNSServer,
		Enable:    true,
		EnterNS:   false,
	}); err != nil {
		return perrors.WithStack(err)
	}

	return nil
}

func (s *Server) recoverDNSServer(_ *core.NetworkCommand) error {
	if _, err := s.svr.SetDNSServer(context.Background(), &pb.SetDNSServerRequest{
		Enable:  false,
		EnterNS: false,
	}); err != nil {
		return perrors.WithStack(err)
	}

	return nil
}

func (s *Server) applyPortOccupied(attack *core.NetworkCommand) error {

	if len(attack.Port) == 0 {
		return nil
	}

	flag, err := checkPortIsListened(attack.Port)
	if err != nil {
		if flag {
			return perrors.Errorf("port %s has been occupied", attack.Port)
		}
		return perrors.WithStack(err)
	}

	if flag {
		return perrors.Errorf("port %s has been occupied", attack.Port)
	}

	args := fmt.Sprintf("-p=%s", attack.Port)
	cmd := bpm.DefaultProcessBuilder("PortOccupyTool", args).Build(context.Background())

	cmd.SysProcAttr = &syscall.SysProcAttr{}
	zapLogger, err := zap.NewDevelopment()
	if err != nil {
		return err
	}
	logger := zapr.NewLogger(zapLogger)
	backgroundProcessManager := bpm.StartBackgroundProcessManager(nil, logger)
	_, err = backgroundProcessManager.StartProcess(context.Background(), cmd)
	if err != nil {
		return perrors.WithStack(err)
	}

	attack.PortPid = int32(cmd.Process.Pid)

	return nil
}

func checkPortIsListened(port string) (bool, error) {
	checkStatement := fmt.Sprintf("lsof -i:%s | awk '{print $2}' | grep -v PID", port)
	cmd := exec.Command("sh", "-c", checkStatement)

	stdout, err := cmd.CombinedOutput()
	if err != nil {
		if err.Error() == "exit status 1" && string(stdout) == "" {
			return false, nil
		}
		log.Error(cmd.String()+string(stdout), zap.Error(err))
		return true, perrors.WithStack(err)
	}

	if string(stdout) == "" {
		return false, nil
	}
	return true, nil
}

func (s *Server) recoverPortOccupied(attack *core.NetworkCommand, _ string) error {

	proc, err := process.NewProcess(attack.PortPid)
	if err != nil {
		if errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, fs.ErrNotExist) {
			log.Warn("Failed to get PortOccupyTool process", zap.Error(err))
			return nil
		}

		return err
	}

	procName, err := proc.Name()
	if err != nil {
		return err
	}

	if !strings.Contains(procName, "PortOccupyTool") {
		log.Warn("the process is not PortOccupyTool, maybe it is killed by manual")
		return nil
	}

	if err := proc.Kill(); err != nil {
		log.Error("the port occupy process kill failed", zap.Error(err))
		return err
	}
	return nil
}

func (n networkAttack) recoverEtcHosts(uid string) error {
	return os.Rename(n.hostsPath+".chaosd."+uid, n.hostsPath)
}

func (s *Server) recoverNICDown(attack *core.NetworkCommand) error {
	NICUpCommand := fmt.Sprintf("ifconfig %s %s up", attack.Device, attack.IPAddress)

	recoverCmd := exec.Command("bash", "-c", NICUpCommand)
	_, err := recoverCmd.CombinedOutput()
	if err != nil {
		return perrors.WithStack(err)
	}

	return nil
}

func (s *Server) recoverFlood(attack *core.NetworkCommand) error {
	proc, err := process.NewProcess(attack.IperfPid)
	if err != nil {
		if errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, fs.ErrNotExist) {
			log.Warn("Failed to get iperf process", zap.Error(err))
			return nil
		}

		return err
	}

	procName, err := proc.Name()
	if err != nil {
		return err
	}

	if !strings.Contains(procName, "iperf") {
		log.Warn("the process is not iperf, maybe it is killed by manual")
		return nil
	}

	if err := proc.Kill(); err != nil {
		log.Error("the iperf process kill failed", zap.Error(err))
		return err
	}

	return nil
}

// getNICIP() uses `ifconfig` to get interfaces' IP. The reason for
// not using net.Interfaces() is that net.Interfaces() can't get
// sub interfaces.
func (s *Server) getNICIP(attack *core.NetworkCommand) error {
	getIPCommand := fmt.Sprintf("ifconfig %s | awk '/inet\\>/ {print $2}'", attack.Device)

	cmd := exec.Command("bash", "-c", getIPCommand)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return perrors.WithStack(err)
	}

	if err = cmd.Start(); err != nil {
		return perrors.WithStack(err)
	}

	stdoutBytes := make([]byte, 1024)
	_, err = stdout.Read(stdoutBytes)
	if err != nil {
		return perrors.WithStack(err)
	}
	// When stdoutBytes is converted to string, the string will be IPAddress with a few unnecessary
	// zeros, which makes IPAddress' format wrong, so the trailing zeros needs to be trimmed.
	attack.IPAddress = strings.TrimRight(string(stdoutBytes), "\n\x00")

	return nil
}
