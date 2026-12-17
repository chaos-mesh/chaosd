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
		if attack.NeedApplyEtcHosts() {
			if err := n.applyEtcHosts(attack, env.AttackUid); err != nil {
				return perrors.WithStack(err)
			}
		}

		if attack.NeedApplyDNSServer() {
			if err := env.Chaos.updateDNSServer(attack); err != nil {
				return perrors.WithStack(err)
			}
		}

	case core.NetworkPortOccupiedAction:
		return env.Chaos.applyPortOccupied(attack)

	case core.NetworkDelayAction, core.NetworkLossAction, core.NetworkCorruptAction, core.NetworkDuplicateAction, core.NetworkBandwidthAction, core.NetworkPartitionAction:
		return env.Chaos.applyNetworkRules(attack, env.AttackUid)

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
	if attack.NeedApplyIPSet() {
		return fmt.Sprintf("chaos-%.16s", uid)
	}
	return ""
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

func (s *Server) applyNetworkRules(attack *core.NetworkCommand, uid string) error {
	lock, err := s.lockNetworkRules()
	if err != nil {
		return err
	}
	defer lock.Close()

	chains, err := s.savedChains("")
	if err != nil {
		return err
	}
	name := ipsetName(attack, uid)
	var added []*pb.Chain
	if attack.NeedAdditionalChains() {
		added, err = attack.AdditionalChain(name, attack.Device, uid)
		if err != nil {
			return err
		}
	}
	var newTC *pb.Tc
	if attack.NeedApplyTC() {
		newTC, err = attack.ToTC(name)
		if err != nil {
			return perrors.WithStack(err)
		}
	}
	previousTCs, err := s.savedTCs("")
	if err != nil {
		return err
	}
	tcs := previousTCs
	if newTC != nil {
		tcs = append(tcs, newTC)
	}
	if err := validateTCDevices(tcs); err != nil {
		return err
	}
	var ipset *pb.IPSet
	if name != "" {
		ipset, err = attack.ToIPSet(name)
		if err != nil {
			return err
		}
		if _, err := s.svr.FlushIPSets(context.Background(), &pb.IPSetsRequest{Ipsets: []*pb.IPSet{ipset}}); err != nil {
			return perrors.WithStack(err)
		}
	}

	// Both daemon calls replace host-wide state and may fail after changing it.
	// Keep the previous rules available even if persisting the new ones fails.
	err = s.replaceNetworkRules(append(chains, added...), tcs)
	var cleanupErr error
	if err == nil {
		err = s.saveNetworkRules(attack, uid, ipset, added, newTC)
		if err == nil {
			return nil
		}
		cleanupErr = s.deleteNetworkRules(uid)
	}
	if rollbackErr := errors.Join(s.replaceNetworkRules(chains, previousTCs), cleanupErr); rollbackErr != nil {
		attack.RollbackFailed = true
		return fmt.Errorf("%w, network rollback failed: %w. Retry recovery for experiment %s", err, rollbackErr, uid)
	}
	return err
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

// List returns newest first for search. Replay in insertion order so TCP
// exceptions still precede the corresponding DROP, even for tied timestamps.
func (s *Server) savedChains(exclude string) ([]*pb.Chain, error) {
	rules, err := s.iptablesRule.List(context.Background())
	if err != nil {
		return nil, perrors.WithStack(err)
	}
	rules = slices.DeleteFunc(rules, func(r *core.IptablesRule) bool { return exclude != "" && r.Experiment == exclude })
	slices.SortFunc(rules, func(a, b *core.IptablesRule) int { return cmp.Compare(a.ID, b.ID) })

	// Older rows lack target, device and TCP flags. Only use the original
	// command when it accounts for the stored chains in their entirety.
	legacy := make(map[string]core.IptablesRuleList)
	for _, rule := range rules {
		if rule.Target == "" {
			legacy[rule.Experiment] = append(legacy[rule.Experiment], rule)
		}
	}
	for uid, rows := range legacy {
		if err := s.restoreLegacyChains(uid, rows); err != nil {
			return nil, perrors.Annotatef(err, "cannot reconstruct iptables rules for experiment %s", uid)
		}
	}
	return core.IptablesRuleList(rules).ToChains(), nil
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
	ipset := ipsetName(cmd, uid)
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

func (s *Server) saveNetworkRules(attack *core.NetworkCommand, uid string, ipset *pb.IPSet, newChains []*pb.Chain, newTC *pb.Tc) error {
	if ipset != nil {
		if err := s.ipsetRule.Set(context.Background(), &core.IPSetRule{
			Name:       ipset.Name,
			Cidrs:      strings.Join(ipset.Cidrs, ","),
			Experiment: uid,
		}); err != nil {
			return perrors.WithStack(err)
		}
	}
	for _, newChain := range newChains {
		if err := s.iptablesRule.Set(context.Background(), &core.IptablesRule{
			Name:       newChain.Name,
			IPSets:     strings.Join(newChain.Ipsets, ","),
			Direction:  pb.Chain_Direction_name[int32(newChain.Direction)],
			Protocol:   newChain.Protocol,
			Target:     newChain.Target,
			Device:     newChain.Device,
			TCPFlags:   newChain.TcpFlags,
			Experiment: uid,
		}); err != nil {
			return perrors.WithStack(err)
		}
	}

	if newTC != nil {
		return s.saveTC(attack, newTC, uid)
	}
	return nil
}

// SetTcs flushes every interface before grouping the supplied rules by device.
func (s *Server) savedTCs(exclude string) ([]*pb.Tc, error) {
	rules, err := s.tcRule.List(context.Background())
	if err != nil {
		return nil, perrors.WithStack(err)
	}
	rules = slices.DeleteFunc(rules, func(r *core.TCRule) bool { return exclude != "" && r.Experiment == exclude })
	slices.SortFunc(rules, func(a, b *core.TCRule) int { return cmp.Compare(a.ID, b.ID) })
	return core.TCRuleList(rules).ToTCs()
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

func (s *Server) saveTC(attack *core.NetworkCommand, newTC *pb.Tc, uid string) error {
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
		return perrors.Errorf("network %s attack not supported", attack.Action)
	}

	tcString, err := json.Marshal(tc)
	if err != nil {
		return perrors.WithStack(err)
	}

	if err := s.tcRule.Set(context.Background(), &core.TCRule{
		Type:       pb.Tc_Type_name[int32(newTC.Type)],
		Device:     attack.Device,
		TC:         string(tcString),
		IPSet:      newTC.Ipset,
		Protocal:   newTC.Protocol,
		SourcePort: newTC.SourcePort,
		EgressPort: newTC.EgressPort,
		Experiment: uid,
	}); err != nil {
		return perrors.WithStack(err)
	}

	return nil
}

func (n networkAttack) applyEtcHosts(attack *core.NetworkCommand, uid string) error {
	recoverFlag := true
	backup := n.hostsPath + ".chaosd." + uid
	backupCmd := exec.Command("/bin/bash", "-c", `mv "$1" "$2" && touch "$1"`, "backup", n.hostsPath, backup)

	defer func() {
		if recoverFlag {
			if err := n.recoverEtcHosts(uid); err != nil {
				log.Error("Error recover env: %s\n", zap.Error(err))
			}
		}
	}()

	stdout, err := backupCmd.CombinedOutput()
	if err != nil {
		log.Error(backupCmd.String()+string(stdout), zap.Error(err))
		return perrors.WithStack(err)
	}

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

	fd, err := os.OpenFile(n.hostsPath, os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return perrors.WithStack(err)
	}
	defer func() {
		if err := fd.Close(); err != nil {
			log.Error("Error closing file: %s\n", zap.Error(err))
		}
	}()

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
	recoverFlag = false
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
		return env.Chaos.recoverNetworkRules(env.AttackUid)
	case core.NetworkNICDownAction:
		return env.Chaos.recoverNICDown(attack)
	case core.NetworkFloodAction:
		return env.Chaos.recoverFlood(attack)
	}
	return nil
}

func (s *Server) recoverNetworkRules(uid string) error {
	lock, err := s.lockNetworkRules()
	if err != nil {
		return err
	}
	defer lock.Close()

	tcs, err := s.savedTCs(uid)
	if err != nil {
		return err
	}
	if err := validateTCDevices(tcs); err != nil {
		return err
	}
	chains, err := s.savedChains(uid)
	if err != nil {
		return err
	}
	if err := s.replaceNetworkRules(chains, tcs); err != nil {
		return err
	}
	return s.deleteNetworkRules(uid)
}

func (s *Server) deleteNetworkRules(uid string) error {
	ctx := context.Background()
	return errors.Join(
		s.iptablesRule.DeleteByExperiment(ctx, uid),
		s.tcRule.DeleteByExperiment(ctx, uid),
		s.ipsetRule.DeleteByExperiment(ctx, uid),
	)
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
	recoverCmd := exec.Command("mv", n.hostsPath+".chaosd."+uid, n.hostsPath)
	stdout, err := recoverCmd.CombinedOutput()
	if err != nil {
		log.Error(recoverCmd.String()+string(stdout), zap.Error(err))
		return perrors.WithStack(err)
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
