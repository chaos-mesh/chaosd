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

package core

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/chaos-mesh/chaos-mesh/api/v1alpha1"
	"github.com/chaos-mesh/chaos-mesh/controllers/podnetworkchaos/netutils"
	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
	"github.com/chaos-mesh/chaos-mesh/pkg/netem"
	"github.com/pingcap/errors"

	"github.com/chaos-mesh/chaosd/pkg/utils"
)

type NetworkCommand struct {
	CommonAttackConfig

	Latency     string `json:"latency,omitempty"`
	Jitter      string `json:"jitter,omitempty"`
	Correlation string `json:"correlation,omitempty"`
	Percent     string `json:"percent,omitempty"`
	Device      string `json:"device,omitempty"`
	SourcePort  string `json:"source-port,omitempty"`
	EgressPort  string `json:"egress-port,omitempty"`
	IPAddress   string `json:"ip-address,omitempty"`
	IPProtocol  string `json:"ip-protocol,omitempty"`
	Hostname    string `json:"hostname,omitempty"`

	Direction string `json:"direction,omitempty"`

	// Read older recovery snapshots that predate persisted network intents.
	RollbackFailed bool `json:"rollback-failed,omitempty" swaggerignore:"true"`

	// used for DNS attack
	DNSServer     string `json:"dns-server,omitempty"`
	DNSIp         string `json:"dns-ip,omitempty"`
	DNSDomainName string `json:"dns-domain-name,omitempty"`

	// used for port occupied or flood
	Port    string `json:"port,omitempty"`
	PortPid int32  `json:"port-pid,omitempty"`

	*BandwidthSpec `json:",inline"`
	// only the packet which match the tcp flag can be accepted, others will be dropped.
	// only set when the IPProtocol is tcp, used for partition.
	AcceptTCPFlags string `json:"accept-tcp-flags,omitempty"`

	// used for flood
	// number of iperf parallel client threads to run
	Parallel int32 `json:"parallel,omitempty"`

	// used for flood
	// the pid of iperf
	IperfPid int32 `json:"iperf-pid,omitempty"`
}

var _ AttackConfig = &NetworkCommand{}

const (
	NetworkDelayAction        = "delay"
	NetworkLossAction         = "loss"
	NetworkCorruptAction      = "corrupt"
	NetworkDuplicateAction    = "duplicate"
	NetworkDNSAction          = "dns"
	NetworkPartitionAction    = "partition"
	NetworkBandwidthAction    = "bandwidth"
	NetworkPortOccupiedAction = "occupied"
	NetworkNICDownAction      = "down"
	NetworkFloodAction        = "flood"

	NetIPSet = "hash:net"
)

func (n *NetworkCommand) Validate() error {
	if err := n.CommonAttackConfig.Validate(); err != nil {
		return err
	}
	switch n.Action {
	case NetworkDelayAction:
		return n.validNetworkDelay()
	case NetworkLossAction, NetworkCorruptAction, NetworkDuplicateAction:
		return n.validNetworkCommon()
	case NetworkDNSAction:
		return n.validNetworkDNS()
	case NetworkPartitionAction:
		return n.validNetworkPartition()
	case NetworkPortOccupiedAction:
		return n.validNetworkOccupied()
	case NetworkBandwidthAction:
		return n.validNetworkBandwidth()
	case NetworkNICDownAction:
		return n.validNetworkNICDown()
	case NetworkFloodAction:
		return n.validNetworkFlood()
	default:
		return errors.Errorf("network action %s not supported", n.Action)
	}
}

func (n *NetworkCommand) validNetworkDelay() error {
	if len(n.Latency) == 0 {
		return errors.New("delay is required")
	}

	if latency, err := time.ParseDuration(n.Latency); err != nil || latency < 0 {
		return errors.New("latency must be a non-negative duration")
	}

	if len(n.Jitter) > 0 {
		if jitter, err := time.ParseDuration(n.Jitter); err != nil || jitter < 0 {
			return errors.New("jitter must be a non-negative duration")
		}
	}

	if !utils.CheckPercent(n.Correlation) {
		return errors.Errorf("correlation %s not valid", n.Correlation)
	}

	if len(n.Device) == 0 {
		return errors.New("device is required")
	}

	if !utils.CheckIPs(n.IPAddress) {
		return errors.Errorf("ip addressed %s not valid", n.IPAddress)
	}

	if len(n.AcceptTCPFlags) > 0 && n.IPProtocol != "tcp" {
		return errors.Errorf("protocol should be 'tcp' when set accept-tcp-flags")
	}

	return checkProtocolAndPorts(n.IPProtocol, n.SourcePort, n.EgressPort)
}

func (n *NetworkCommand) validNetworkBandwidth() error {
	if strings.TrimSpace(n.Device) == "" {
		return errors.New("device is required")
	}
	if n.BandwidthSpec == nil || n.Limit == 0 || n.Buffer == 0 {
		return errors.New("bandwidth requires a positive limit and buffer")
	}
	if rate, err := convertUnitToBytes(n.Rate, true); err != nil || rate == 0 {
		return errors.New("bandwidth rate must be positive with a bps, kbps, mbps, gbps or tbps suffix")
	}
	// Cobra binds these flags to preallocated zero values.
	peak := n.Peakrate != nil && *n.Peakrate != 0
	burst := n.Minburst != nil && *n.Minburst != 0
	if peak != burst {
		return errors.New("peakrate and minburst must be set together")
	}

	return nil
}

func (n *NetworkCommand) validNetworkCommon() error {
	if len(n.Percent) == 0 {
		return errors.New("percent is required")
	}

	if !utils.CheckPercent(n.Percent) {
		return errors.Errorf("percent %s not valid", n.Percent)
	}

	if !utils.CheckPercent(n.Correlation) {
		return errors.Errorf("correlation %s not valid", n.Correlation)
	}

	if len(n.Device) == 0 {
		return errors.New("device is required")
	}

	if !utils.CheckIPs(n.IPAddress) {
		return errors.Errorf("ip addressed %s not valid", n.IPAddress)
	}

	return checkProtocolAndPorts(n.IPProtocol, n.SourcePort, n.EgressPort)
}

func (n *NetworkCommand) validNetworkPartition() error {
	if len(n.Device) == 0 {
		return errors.New("device is required")
	}

	if !utils.CheckIPs(n.IPAddress) {
		return errors.Errorf("ip addressed %s not valid", n.IPAddress)
	}

	if n.Direction != "to" && n.Direction != "from" && n.Direction != "both" {
		return errors.Errorf("direction should be one of to, from or both, but got %s", n.Direction)
	}

	if len(n.AcceptTCPFlags) > 0 && n.IPProtocol != "tcp" {
		return errors.Errorf("protocol should be 'tcp' when set accept-tcp-flags")
	}

	if !utils.CheckIPProtocols(n.IPProtocol) {
		return errors.Errorf("ip protocols %s not valid", n.IPProtocol)
	}

	return nil
}

func (n *NetworkCommand) validNetworkDNS() error {
	if !n.NeedApplyDNSServer() && !n.NeedApplyEtcHosts() {
		return errors.New("specify dns-server or both dns-domain-name and dns-ip")
	}

	if !utils.CheckIPs(n.DNSServer) {
		return errors.Errorf("server addresse %s not valid", n.DNSServer)
	}

	if !utils.CheckIPs(n.DNSIp) {
		return errors.Errorf("ip addresse %s not valid", n.DNSIp)
	}

	if (len(n.DNSDomainName) != 0 && len(n.DNSIp) == 0) || (len(n.DNSDomainName) == 0 && len(n.DNSIp) != 0) {
		return errors.Errorf("DNS host %s must match a DNS ip %s", n.DNSDomainName, n.DNSIp)
	}

	return nil
}

func (n *NetworkCommand) validNetworkOccupied() error {
	if len(n.Port) == 0 {
		return errors.New("port is required")
	}
	return nil
}

func (n *NetworkCommand) validNetworkNICDown() error {
	if len(n.Device) == 0 {
		return errors.New("device is required")
	}
	_, err := n.NICDownDuration()
	return err
}

// NICDownDuration prepares the sleep argument before the interface is disabled.
// Keep the original duration for scheduling and recovery.
func (n *NetworkCommand) NICDownDuration() (string, error) {
	d, err := time.ParseDuration(n.Duration)
	if err == nil && (d > 0 || (d == 0 && n.Cron() == "")) {
		return strconv.FormatFloat(d.Seconds(), 'f', -1, 64), nil
	}
	if n.Cron() == "" && (n.Duration == "-1" || validSleepDuration(n.Duration)) {
		return n.Duration, nil
	}
	return "", errors.New("invalid network down duration, e.g. 500ms or 1m30s")
}

// GNU sleep also accepts bare seconds, days and multiple operands such as "1d 2h".
var sleepOperand = regexp.MustCompile(`^([+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)[smhd]?$`)

func validSleepDuration(value string) bool {
	parts := strings.Fields(value)
	for _, part := range parts {
		match := sleepOperand.FindStringSubmatch(part)
		if match == nil {
			return false
		}
		if _, err := strconv.ParseFloat(match[1], 64); err != nil {
			return false
		}
	}
	return len(parts) > 0
}

var decimalNumber = regexp.MustCompile("^(?:[0-9]+(?:[.][0-9]*)?|[.][0-9]+)$")

// iperf 2 accepts a bitrate, a mean and deviation, or a packet rate.
func validIperfRate(rate string) bool {
	value, packets := strings.CutSuffix(rate, "pps")
	mean, deviation, variable := strings.Cut(value, ",")
	valid := func(s string) bool {
		if len(s) > 0 && strings.ContainsRune("kmgKMG", rune(s[len(s)-1])) {
			s = s[:len(s)-1]
		}
		n, err := strconv.ParseFloat(s, 64)
		return err == nil && n > 0 && decimalNumber.MatchString(s)
	}
	return valid(mean) && (!variable || (!packets && valid(deviation)))
}

func (n *NetworkCommand) validNetworkFlood() error {
	if net.ParseIP(n.IPAddress) == nil {
		return errors.New("flood requires a single IP address")
	}
	if port, err := strconv.ParseUint(n.Port, 10, 16); err != nil || port == 0 {
		return errors.New("port must be between 1 and 65535")
	}
	if n.Parallel <= 0 {
		return errors.New("parallel must be positive")
	}
	if n.BandwidthSpec == nil || !validIperfRate(n.Rate) {
		return errors.New("invalid iperf rate, e.g. 10M or 100pps")
	}
	_, err := n.IperfDuration()
	return err
}

// IperfDuration returns seconds for iperf without changing the scheduler's duration.
func (n *NetworkCommand) IperfDuration() (string, error) {
	// iperf 2 truncates positive durations to whole centiseconds.
	const minDuration = 10 * time.Millisecond
	if n.Cron() == "" && decimalNumber.MatchString(n.Duration) {
		// Only an explicit numeric zero requests an unlimited run.
		seconds, err := strconv.ParseFloat(n.Duration, 64)
		if err == nil && (seconds >= minDuration.Seconds() || strings.Trim(n.Duration, "0.") == "") {
			return n.Duration, nil
		}
	}
	d, err := time.ParseDuration(n.Duration)
	if err != nil || d < minDuration {
		return "", errors.New("flood duration must be at least 10ms (immediate floods also accept 0 for unlimited)")
	}
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64), nil
}

func (n *NetworkCommand) CompleteDefaults() {
	n.Kind = NetworkAttack
	n.RollbackFailed = false
	if n.Action != NetworkFloodAction {
		n.Parallel = 0
	}
	switch n.Action {
	case NetworkDelayAction:
		n.setDefaultForNetworkDelay()
	case NetworkLossAction:
		n.setDefaultForNetworkLoss()
	case NetworkDuplicateAction:
		n.setDefaultForNetworkDuplicate()
	case NetworkCorruptAction:
		n.setDefaultForNetworkCorrupt()
	}
}

func (n *NetworkCommand) setDefaultForNetworkDelay() {
	if len(n.Jitter) == 0 {
		n.Jitter = "0ms"
	}

	if len(n.Correlation) == 0 {
		n.Correlation = "0"
	}
}

func (n *NetworkCommand) setDefaultForNetworkLoss() {
	if len(n.Correlation) == 0 {
		n.Correlation = "0"
	}
}

func (n *NetworkCommand) setDefaultForNetworkDuplicate() {
	if len(n.Correlation) == 0 {
		n.Correlation = "0"
	}
}

func (n *NetworkCommand) setDefaultForNetworkCorrupt() {
	if len(n.Correlation) == 0 {
		n.Correlation = "0"
	}
}

func checkProtocolAndPorts(p string, sports string, dports string) error {
	if !utils.CheckPorts(sports) {
		return errors.Errorf("source ports %s not valid", sports)
	}

	if !utils.CheckPorts(dports) {
		return errors.Errorf("egress ports %s not valid", dports)
	}

	if !utils.CheckIPProtocols(p) {
		return errors.Errorf("ip protocols %s not valid", p)
	}

	if len(sports) > 0 || len(dports) > 0 {
		if p == "tcp" || p == "udp" {
			return nil
		}

		return errors.New("ip protocol is required")
	}

	return nil
}

func (n NetworkCommand) RecoverData() string {
	data, _ := json.Marshal(n)

	return string(data)
}

func (n *NetworkCommand) ToDelayNetem() (*pb.Netem, error) {
	delayTime, err := time.ParseDuration(n.Latency)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	jitter, err := time.ParseDuration(n.Jitter)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	corr, err := strconv.ParseFloat(n.Correlation, 32)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	netem := &pb.Netem{
		Time:      delayTime.String(),
		DelayCorr: float32(corr),
		Jitter:    jitter.String(),
	}

	return netem, nil
}

func (n *NetworkCommand) ToLossNetem() (*pb.Netem, error) {
	percent, corr, err := n.parsePercentAndCorr()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &pb.Netem{
		Loss:     float32(percent),
		LossCorr: float32(corr),
	}, nil
}

func (n *NetworkCommand) parsePercentAndCorr() (percent float64, corr float64, err error) {
	percent, err = strconv.ParseFloat(n.Percent, 32)
	if err != nil {
		return 0, 0, errors.WithStack(err)
	}

	corr, err = strconv.ParseFloat(n.Correlation, 32)
	if err != nil {
		return 0, 0, errors.WithStack(err)
	}
	return
}

func (n *NetworkCommand) ToCorruptNetem() (*pb.Netem, error) {
	percent, corr, err := n.parsePercentAndCorr()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &pb.Netem{
		Corrupt:     float32(percent),
		CorruptCorr: float32(corr),
	}, nil
}

func (n *NetworkCommand) ToDuplicateNetem() (*pb.Netem, error) {
	percent, corr, err := n.parsePercentAndCorr()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &pb.Netem{
		Duplicate:     float32(percent),
		DuplicateCorr: float32(corr),
	}, nil
}

func (n *NetworkCommand) ToTC(ipset string) (*pb.Tc, error) {
	if n.Action == NetworkBandwidthAction {
		tbf, err := netem.FromBandwidth(&v1alpha1.BandwidthSpec{
			Rate:     n.Rate,
			Limit:    n.Limit,
			Buffer:   n.Buffer,
			Peakrate: n.Peakrate,
			Minburst: n.Minburst,
		})

		if err != nil {
			return nil, err
		}

		return &pb.Tc{
			Type:   pb.Tc_BANDWIDTH,
			Tbf:    tbf,
			Ipset:  ipset,
			Device: n.Device,
		}, nil
	}

	tc := &pb.Tc{
		Type:       pb.Tc_NETEM,
		Ipset:      ipset,
		Protocol:   n.IPProtocol,
		SourcePort: n.SourcePort,
		EgressPort: n.EgressPort,
		Device:     n.Device,
	}

	var (
		netem *pb.Netem
		err   error
	)
	switch n.Action {
	case NetworkDelayAction:
		if netem, err = n.ToDelayNetem(); err != nil {
			return nil, errors.WithStack(err)
		}
	case NetworkLossAction:
		if netem, err = n.ToLossNetem(); err != nil {
			return nil, errors.WithStack(err)
		}
	case NetworkCorruptAction:
		if netem, err = n.ToCorruptNetem(); err != nil {
			return nil, errors.WithStack(err)
		}
	case NetworkDuplicateAction:
		if netem, err = n.ToDuplicateNetem(); err != nil {
			return nil, errors.WithStack(err)
		}
	case NetworkPartitionAction:

	default:
		return nil, errors.Errorf("action %s not supported", n.Action)
	}

	tc.Netem = netem

	return tc, nil
}

func (n *NetworkCommand) ToIPSet(name string) (*pb.IPSet, error) {
	var (
		cidrs []string
		err   error
	)
	if len(n.IPAddress) > 0 {
		cidrs, err = utils.ResolveCidrs(strings.Split(n.IPAddress, ","))
		if err != nil {
			return nil, errors.WithStack(err)
		}
	}

	if len(n.Hostname) > 0 {
		cs, err := utils.ResolveCidrs(strings.Split(n.Hostname, ","))
		if err != nil {
			return nil, errors.WithStack(err)
		}
		cidrs = append(cidrs, cs...)
	}

	return &pb.IPSet{
		Name:  name,
		Cidrs: cidrs,
		Type:  NetIPSet,
	}, nil
}

func (n *NetworkCommand) NeedApplyIPSet() bool {
	if len(n.IPAddress) > 0 || len(n.Hostname) > 0 {
		return true
	}

	return false
}

func (n *NetworkCommand) NeedApplyTC() bool {
	switch n.Action {
	case NetworkDelayAction, NetworkLossAction, NetworkCorruptAction, NetworkDuplicateAction, NetworkBandwidthAction:
		return true
	default:
		return false
	}
}

func (n *NetworkCommand) AdditionalChain(ipset, device, uid string) ([]*pb.Chain, error) {
	chains := make([]*pb.Chain, 0, 2)
	var toChains, fromChains []*pb.Chain
	var err error

	if n.Direction == "to" || n.Direction == "both" {
		toChains, err = n.getAdditionalChain(ipset, device, "to", uid)
		if err != nil {
			return nil, err
		}
	}

	if n.Direction == "from" || n.Direction == "both" {
		fromChains, err = n.getAdditionalChain(ipset, device, "from", uid)
		if err != nil {
			return nil, err
		}
	}

	chains = append(chains, toChains...)
	chains = append(chains, fromChains...)

	return chains, nil
}

func (n *NetworkCommand) getAdditionalChain(ipset, device, direction, uid string) ([]*pb.Chain, error) {
	var directionStr string
	var directionChain pb.Chain_Direction
	switch direction {
	case "to":
		directionStr = "OUTPUT"
		directionChain = pb.Chain_OUTPUT
	case "from":
		directionStr = "INPUT"
		directionChain = pb.Chain_INPUT
	default:
		return nil, errors.Errorf("direction %s not supported", n.Direction)
	}

	chains := make([]*pb.Chain, 0, 2)
	// The `targetLength`s in `netutils.CompressName()` are different because of
	// the need to distinguish between the different chains.
	if len(n.AcceptTCPFlags) > 0 {
		chains = append(chains, &pb.Chain{
			Name:      fmt.Sprintf("%s/%s", directionStr, netutils.CompressName(uid, 19, "")),
			Ipsets:    []string{ipset},
			Direction: directionChain,
			Protocol:  n.IPProtocol,
			TcpFlags:  n.AcceptTCPFlags,
			Target:    "ACCEPT",
			Device:    device,
		})
	}

	if n.Action == NetworkPartitionAction {
		chains = append(chains, &pb.Chain{
			Name:      fmt.Sprintf("%s/%s", directionStr, netutils.CompressName(uid, 20, "")),
			Ipsets:    []string{ipset},
			Direction: directionChain,
			Protocol:  n.IPProtocol,
			Target:    "DROP",
			Device:    device,
		})
	}
	return chains, nil
}

func (n *NetworkCommand) NeedApplyEtcHosts() bool {
	if len(n.DNSDomainName) > 0 || len(n.DNSIp) > 0 {
		return true
	}

	return false
}

func (n *NetworkCommand) NeedApplyDNSServer() bool {
	return len(n.DNSServer) > 0
}

func (n *NetworkCommand) NeedAdditionalChains() bool {
	if n.Action == NetworkPartitionAction || (n.Action == NetworkDelayAction && len(n.AcceptTCPFlags) != 0) {
		return true
	}
	return false
}

func NewNetworkCommand() *NetworkCommand {
	return &NetworkCommand{
		Kind: NetworkAttack,
		// Set before JSON binding so an explicit zero can be rejected.
		Parallel: 1,
		BandwidthSpec: &BandwidthSpec{
			Peakrate: new(uint64),
			Minburst: new(uint32),
		},
	}
}
