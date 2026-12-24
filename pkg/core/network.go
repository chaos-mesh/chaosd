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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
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

	// used for delay
	// percentage of packets sent immediately instead of being delayed, which reorders them
	Reorder            string `json:"reorder,omitempty"`
	ReorderCorrelation string `json:"reorder-correlation,omitempty"`
	// minimum distance between reordered packets: at least ReorderGap-1 packets are delayed after each reordered packet
	ReorderGap int `json:"reorder-gap,omitempty"`

	Direction string `json:"direction,omitempty"`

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

	// used for down
	// the pid of the helper that restores the interface after the duration
	NICDownPid int32 `json:"nic-down-pid,omitempty" swaggerignore:"true"`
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
	n.Device = strings.TrimSpace(n.Device)
	n.Port = strings.TrimSpace(n.Port)
	if n.NeedApplyTC() || n.Action == NetworkPartitionAction {
		return n.validateNetworkRules()
	}
	switch n.Action {
	case NetworkDNSAction:
		return n.validNetworkDNS()
	case NetworkPortOccupiedAction:
		return validateNetworkPort(n.Port)
	case NetworkNICDownAction:
		return n.validNetworkNICDown()
	case NetworkFloodAction:
		return n.validNetworkFlood()
	default:
		return errors.Errorf("network action %s not supported", n.Action)
	}
}

func (n *NetworkCommand) validNetworkDelay() error {
	n.Latency = strings.TrimSpace(n.Latency)
	n.Jitter = strings.TrimSpace(n.Jitter)
	latency, err := time.ParseDuration(n.Latency)
	if err != nil || latency < 0 {
		return errors.New("latency must be a non-negative duration")
	}

	if jitter, err := time.ParseDuration(n.Jitter); err != nil || jitter < 0 {
		return errors.New("jitter must be a non-negative duration")
	}
	return n.validNetworkReorder(latency)
}

func (n *NetworkCommand) validNetworkReorder(latency time.Duration) error {
	n.Reorder = strings.TrimSpace(n.Reorder)
	n.ReorderCorrelation = strings.TrimSpace(n.ReorderCorrelation)
	if len(n.Reorder) == 0 {
		// reorder-correlation defaults to "0" and only takes effect with reorder.
		if n.ReorderCorrelation != "0" || n.ReorderGap != 0 {
			return errors.New("reorder is required when reorder-correlation or reorder-gap is set")
		}
		return nil
	}

	if !utils.CheckPercent(n.Reorder) {
		return errors.Errorf("reorder %s not valid", n.Reorder)
	}

	if n.ReorderCorrelation == "" || !utils.CheckPercent(n.ReorderCorrelation) {
		return errors.Errorf("reorder-correlation %q not valid", n.ReorderCorrelation)
	}

	if n.ReorderGap < 0 {
		return errors.Errorf("reorder-gap %d not valid", n.ReorderGap)
	}

	// netem reorders packets by sending some of them without the delay,
	// so reordering has no effect unless packets are delayed.
	if latency == 0 {
		return errors.New("latency must be greater than 0 when reorder is set")
	}

	return nil
}

func (n *NetworkCommand) validateNetworkRules() error {
	if n.Device == "" {
		return errors.New("device is required")
	}
	n.IPAddress = strings.TrimSpace(n.IPAddress)
	n.Hostname = strings.TrimSpace(n.Hostname)
	if !utils.CheckIPs(n.IPAddress) {
		return errors.Errorf("ip addressed %s not valid", n.IPAddress)
	}
	if n.Action == NetworkBandwidthAction {
		return n.validNetworkBandwidth()
	}

	n.IPProtocol = strings.TrimSpace(n.IPProtocol)
	if !utils.CheckIPProtocols(n.IPProtocol) {
		return errors.Errorf("ip-protocol %q must be tcp, udp, icmp or all", n.IPProtocol)
	}
	n.AcceptTCPFlags = strings.TrimSpace(n.AcceptTCPFlags)
	if n.AcceptTCPFlags != "" && n.NeedAdditionalChains() && n.IPProtocol != "tcp" {
		return errors.New("protocol should be 'tcp' when set accept-tcp-flags")
	}
	if n.Action == NetworkPartitionAction {
		n.Direction = strings.TrimSpace(n.Direction)
		if n.Direction != "to" && n.Direction != "from" && n.Direction != "both" {
			return errors.Errorf("direction should be one of to, from or both, but got %s", n.Direction)
		}
		return nil
	}
	return n.validateNetem()
}

func (n *NetworkCommand) validNetworkBandwidth() error {
	if n.BandwidthSpec == nil || n.Limit == 0 || n.Buffer == 0 {
		return errors.New("bandwidth requires a positive limit and buffer")
	}
	n.Rate = strings.TrimSpace(n.Rate)
	if !validBandwidthRate(n.Rate) {
		return errors.New("bandwidth rate must be positive with a bps, kbps, mbps, gbps or tbps suffix and no spaces, e.g. 10mbps")
	}
	if (n.Peakrate == nil) != (n.Minburst == nil) {
		return errors.New("peakrate and minburst must be set together")
	}
	if n.Peakrate != nil && (*n.Peakrate == 0 || *n.Minburst == 0) {
		return errors.New("peakrate and minburst must be positive")
	}
	return nil
}

func (n *NetworkCommand) validateNetem() error {
	n.SourcePort = strings.TrimSpace(n.SourcePort)
	n.EgressPort = strings.TrimSpace(n.EgressPort)
	if !utils.CheckPorts(n.SourcePort) {
		return errors.Errorf("source ports %s not valid", n.SourcePort)
	}
	if !utils.CheckPorts(n.EgressPort) {
		return errors.Errorf("egress ports %s not valid", n.EgressPort)
	}
	if (n.SourcePort != "" || n.EgressPort != "") && n.IPProtocol != "tcp" && n.IPProtocol != "udp" {
		return errors.New("ip protocol is required")
	}

	n.Correlation = strings.TrimSpace(n.Correlation)
	if n.Correlation == "" || !utils.CheckPercent(n.Correlation) {
		return errors.Errorf("correlation %q not valid", n.Correlation)
	}
	if n.Action == NetworkDelayAction {
		return n.validNetworkDelay()
	}

	n.Percent = strings.TrimSpace(n.Percent)
	if percent, err := strconv.ParseFloat(n.Percent, 32); err != nil || !(percent > 0 && percent <= 100) {
		return errors.New("percent must be greater than 0 and at most 100")
	}
	return nil
}

func (n *NetworkCommand) validNetworkDNS() error {
	n.DNSServer = strings.TrimSpace(n.DNSServer)
	n.DNSIp = strings.TrimSpace(n.DNSIp)
	n.DNSDomainName = strings.TrimSpace(n.DNSDomainName)
	if !n.NeedApplyDNSServer() && !n.NeedApplyEtcHosts() {
		return errors.New("specify dns-server or both dns-domain-name and dns-ip")
	}
	if n.NeedApplyDNSServer() && net.ParseIP(n.DNSServer) == nil {
		return errors.New("dns-server must be a single IP address")
	}
	if (n.DNSDomainName == "") != (n.DNSIp == "") {
		return errors.New("dns-domain-name and dns-ip must be supplied together")
	}
	if n.DNSIp != "" && net.ParseIP(n.DNSIp) == nil {
		return errors.New("dns-ip must be a single IP address")
	}
	for _, r := range n.DNSDomainName {
		if r == '#' || r == ',' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("dns-domain-name must be a single hostname")
		}
	}

	return nil
}

func validateNetworkPort(value string) error {
	if port, err := strconv.ParseUint(value, 10, 16); err != nil || port == 0 {
		return errors.New("port must be between 1 and 65535")
	}
	return nil
}

func (n *NetworkCommand) validNetworkNICDown() error {
	if len(n.Device) == 0 {
		return errors.New("device is required")
	}
	if strings.HasPrefix(n.Device, "-") || strings.ContainsFunc(n.Device, func(r rune) bool {
		return r == '/' || unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return errors.Errorf("device %q is not a network interface name", n.Device)
	}
	_, err := n.NICDownDuration()
	return err
}

// Scheduled attacks require Go durations. Immediate attacks also accept bare seconds.
// Leave Duration unchanged for scheduling and recovery.
func (n *NetworkCommand) networkDurationSeconds() (float64, error) {
	if d, err := time.ParseDuration(n.Duration); err == nil && d > 0 {
		return d.Seconds(), nil
	}
	if n.Cron() == "" {
		seconds, err := strconv.ParseFloat(n.Duration, 64)
		nanos := seconds * float64(time.Second)
		if err == nil && nanos >= 1 && nanos < float64(math.MaxInt64) {
			return seconds, nil
		}
	}
	return 0, errors.New("duration must be positive, e.g. 500ms or 30s")
}

// NICDownDuration prepares the sleep argument before the interface is disabled.
func (n *NetworkCommand) NICDownDuration() (string, error) {
	seconds, err := n.networkDurationSeconds()
	if err != nil {
		return "", err
	}
	return strconv.FormatFloat(seconds, 'f', -1, 64), nil
}

func (n *NetworkCommand) validNetworkFlood() error {
	n.IPAddress = strings.TrimSpace(n.IPAddress)
	if net.ParseIP(n.IPAddress) == nil {
		return errors.New("flood requires a single IP address")
	}
	if err := validateNetworkPort(n.Port); err != nil {
		return err
	}
	if n.Parallel <= 0 {
		return errors.New("parallel must be positive")
	}
	if n.BandwidthSpec == nil {
		return errors.New("rate is required")
	}
	n.Rate = strings.TrimSpace(n.Rate)
	mean, deviation, _ := strings.Cut(n.Rate, ",")
	// Leave units and the deviation value to iperf.
	number := strings.TrimRightFunc(strings.TrimSpace(mean), func(r rune) bool {
		return ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
	})
	rate, err := strconv.ParseFloat(number, 64)
	if err != nil || rate <= 0 || strings.ContainsFunc(strings.TrimSpace(deviation), unicode.IsSpace) {
		return errors.New("rate must be positive with no spaces before units, e.g. 1m or 10M, 1M")
	}
	_, err = n.IperfDuration()
	return err
}

// IperfDuration returns seconds for iperf without changing the scheduler's duration.
func (n *NetworkCommand) IperfDuration() (string, error) {
	seconds, err := n.networkDurationSeconds()
	if err != nil {
		return "", err
	}
	// iperf 2 truncates to whole centiseconds. Zero means unlimited.
	if seconds < (10 * time.Millisecond).Seconds() {
		return "", errors.New("flood duration must be at least 10ms")
	}
	return strconv.FormatFloat(seconds, 'f', -1, 64), nil
}

func (n *NetworkCommand) CompleteDefaults() {
	n.Kind = NetworkAttack
	if n.Action != NetworkFloodAction {
		n.Parallel = 0
	}
	if n.Action != NetworkDelayAction {
		n.Jitter = ""
		n.ReorderCorrelation = ""
	}
	switch n.Action {
	case NetworkDelayAction, NetworkLossAction, NetworkDuplicateAction, NetworkCorruptAction:
	default:
		n.Correlation = ""
	}
}

func (n NetworkCommand) RecoverData() string {
	data, _ := json.Marshal(n)

	return string(data)
}

// ToDelaySpec returns the delay settings, including packet reordering, of a delay attack.
func (n *NetworkCommand) ToDelaySpec() *DelaySpec {
	spec := &DelaySpec{
		Latency:     n.Latency,
		Correlation: n.Correlation,
		Jitter:      n.Jitter,
	}

	if len(n.Reorder) > 0 {
		spec.Reorder = &ReorderSpec{
			Reorder:     n.Reorder,
			Correlation: n.ReorderCorrelation,
			Gap:         n.ReorderGap,
		}
	}

	return spec
}

func (n *NetworkCommand) ToDelayNetem() (*pb.Netem, error) {
	return n.ToDelaySpec().ToNetem()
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
		tbf, err := n.ToTbf()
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

// Match Chaos Mesh netutils.CompressName with an empty suffix for existing chains.
func compressName(uid string, length int) string {
	if len(uid) < 6 {
		return uid + "_"
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(uid[5:])))
	return uid[:5] + "_" + hash[:length-7] + "_"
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
	// ACCEPT and DROP chains use different lengths to distinguish them.
	if len(n.AcceptTCPFlags) > 0 {
		chains = append(chains, &pb.Chain{
			Name:      fmt.Sprintf("%s/%s", directionStr, compressName(uid, 19)),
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
			Name:      fmt.Sprintf("%s/%s", directionStr, compressName(uid, 20)),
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
		// Apply defaults before binding so explicit empty strings and zero reach validation.
		Parallel:           1,
		Jitter:             "0ms",
		Correlation:        "0",
		ReorderCorrelation: "0",
		BandwidthSpec:      &BandwidthSpec{},
	}
}
