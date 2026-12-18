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
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/chaos-mesh/chaos-mesh/pkg/bpm"
	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	"github.com/go-logr/zapr"
	perrors "github.com/pingcap/errors"
	"github.com/pingcap/log"
	"github.com/shirou/gopsutil/v4/process"
	"go.uber.org/zap"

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
		const script = `ifconfig "$1" down && sleep "$3" && ifconfig "$1" "$2" up`
		cmd := exec.Command("bash", "-c", script, "network-down", attack.Device, attack.IPAddress, duration)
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

type networkRules struct {
	chains []*pb.Chain
	tcs    []*pb.Tc
}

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

func replayRules(rows storedRules, exclude string) (networkRules, error) {
	if exclude != "" {
		rows.chains = slices.DeleteFunc(slices.Clone(rows.chains), func(r *core.IptablesRule) bool { return r.Experiment == exclude })
		rows.tcs = slices.DeleteFunc(slices.Clone(rows.tcs), func(r *core.TCRule) bool { return r.Experiment == exclude })
	}
	tcs, err := rows.tcs.ToTCs()
	if err != nil {
		return networkRules{}, err
	}
	return networkRules{rows.chains.ToChains(), tcs}, nil
}

func (s *Server) applyNetworkRules(attack *core.NetworkCommand, env Environment) error {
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

	s.networkMu.Lock()
	defer s.networkMu.Unlock()

	rows, err := s.savedRules()
	if err != nil {
		return err
	}
	before, err := replayRules(rows, "")
	if err != nil {
		return err
	}
	after := networkRules{append(before.chains, added...), before.tcs}
	if newTC != nil {
		after.tcs = append(after.tcs, newTC)
	}
	if err := validateTCDevices(after.tcs); err != nil {
		return core.ErrAttackConfigValidation.WrapWithNoMessage(err)
	}

	ctx := context.Background()
	if ipset != nil {
		if _, err := s.svr.FlushIPSets(ctx, &pb.IPSetsRequest{Ipsets: []*pb.IPSet{ipset}}); err != nil {
			return perrors.WithStack(err)
		}
	}
	if err := s.replaceNetworkRules(after.chains, after.tcs); err != nil {
		_ = s.replaceNetworkRules(before.chains, before.tcs)
		return err
	}
	if err := s.expStore.SaveNetworkRules(ctx, uid, change); err != nil {
		_ = s.replaceNetworkRules(before.chains, before.tcs)
		return err
	}
	return nil
}

func (s *Server) recoverNetworkRules(uid string) error {
	s.networkMu.Lock()
	defer s.networkMu.Unlock()

	rows, err := s.savedRules()
	if err != nil {
		return err
	}
	after, err := replayRules(rows, uid)
	if err != nil {
		return err
	}
	if err := s.replaceNetworkRules(after.chains, after.tcs); err != nil {
		return err
	}
	return s.expStore.SaveNetworkRules(context.Background(), uid, &core.NetworkRuleChange{Remove: true})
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

func hasTCFilter(tc *pb.Tc) bool {
	return tc.Ipset != "" || tc.Protocol != "" || tc.SourcePort != "" || tc.EgressPort != ""
}

func validateTCDevices(tcs []*pb.Tc) error {
	// The daemon reuses TC-TABLES-0 on every device with filters,
	// but iptables chains share a namespace. Reject collisions before flushing.
	var filtered *pb.Tc
	for _, tc := range tcs {
		if !hasTCFilter(tc) {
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

func (s *Server) applyFlood(attack *core.NetworkCommand) error {
	seconds, err := attack.IperfDuration()
	if err != nil {
		return err
	}
	cmd := bpm.DefaultProcessBuilder(
		"iperf", "-u", "-c", attack.IPAddress,
		"-t", seconds,
		"-p", attack.Port,
		"-P", strconv.Itoa(int(attack.Parallel)),
		"-b", attack.Rate,
	).Build(context.Background())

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
		return n.recoverDNS(attack, env)
	case core.NetworkDelayAction, core.NetworkLossAction, core.NetworkCorruptAction, core.NetworkDuplicateAction, core.NetworkBandwidthAction, core.NetworkPartitionAction:
		return env.Chaos.recoverNetworkRules(env.AttackUid)
	case core.NetworkPortOccupiedAction:
		return env.Chaos.recoverPortOccupied(attack, env.AttackUid)
	case core.NetworkNICDownAction:
		return env.Chaos.recoverNICDown(attack)
	case core.NetworkFloodAction:
		return env.Chaos.recoverFlood(attack)
	}
	return nil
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
