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
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/utils"
)

func hasTCFilter(tc *pb.Tc) bool {
	return tc.Ipset != "" || tc.Protocol != "" || tc.SourcePort != "" || tc.EgressPort != ""
}

// validateTCFilters checks only the proposed last rule. Global rules run before
// classification. Rules in one filter group are chained, but two different
// groups matching one packet would overwrite its CLASSIFY target in map order.
func validateTCFilters(tcs []*pb.Tc, sets []*core.IPSetRule) error {
	if len(tcs) < 2 || !hasTCFilter(tcs[len(tcs)-1]) {
		return nil
	}
	next := tcs[len(tcs)-1]
	src, dst := tcPorts(next.SourcePort), tcPorts(next.EgressPort)
	for _, old := range tcs[:len(tcs)-1] {
		if old.Device != next.Device || !hasTCFilter(old) {
			continue
		}
		oldSrc := tcPorts(old.SourcePort)
		// The daemon's abstractTcFilter uses EgressPort twice when a
		// source port is present. Only the first rule's source is applied.
		if old.Ipset == next.Ipset && old.Protocol == next.Protocol && old.EgressPort == next.EgressPort {
			if slices.Equal(oldSrc, src) {
				continue
			}
			if len(oldSrc) > 0 && len(src) > 0 {
				return core.ErrAttackConfigValidation.New("traffic control on %q would merge different source ports", next.Device)
			}
		}
		if old.Protocol != next.Protocol && old.Protocol != "" && old.Protocol != "all" && next.Protocol != "" && next.Protocol != "all" {
			continue
		}
		if !portsOverlap(oldSrc, src) || !portsOverlap(tcPorts(old.EgressPort), dst) {
			continue
		}
		overlap, err := tcSetsOverlap(old.Ipset, next.Ipset, sets)
		if err != nil {
			return err
		}
		if overlap {
			return core.ErrAttackConfigValidation.New("overlapping traffic control filters on %q would select different classes", next.Device)
		}
	}
	return nil
}

type tcPortRange struct{ first, last int }

// The command validates numeric ports. Merge adjacent ranges so equivalent
// source lists can safely share the daemon's filter group.
func tcPorts(s string) []tcPortRange {
	var ranges []tcPortRange
	if s == "" {
		return nil
	}
	for part := range strings.SplitSeq(s, ",") {
		lo, hi, span := strings.Cut(part, ":")
		if !span {
			hi = lo
		}
		first, _ := strconv.Atoi(lo)
		last, _ := strconv.Atoi(hi)
		ranges = append(ranges, tcPortRange{first, last})
	}
	slices.SortFunc(ranges, func(a, b tcPortRange) int { return cmp.Compare(a.first, b.first) })
	merged := ranges[:0]
	for _, r := range ranges {
		if n := len(merged); n > 0 && r.first <= merged[n-1].last+1 {
			merged[n-1].last = max(merged[n-1].last, r.last)
		} else {
			merged = append(merged, r)
		}
	}
	return merged
}

func portsOverlap(a, b []tcPortRange) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, x := range a {
		for _, y := range b {
			if x.first <= y.last && y.first <= x.last {
				return true
			}
		}
	}
	return false
}

func tcSetsOverlap(a, b string, sets []*core.IPSetRule) (bool, error) {
	// Use saved CIDRs, never re-resolve hostnames under the rule lock.
	var prefixes [2][]netip.Prefix
	for i, name := range []string{a, b} {
		if name == "" {
			continue
		}
		index := slices.IndexFunc(sets, func(set *core.IPSetRule) bool { return set.Name == name })
		if index < 0 {
			return false, fmt.Errorf("missing traffic control IP set %q", name)
		}
		if sets[index].Cidrs == "" {
			return false, nil
		}
		for addr := range strings.SplitSeq(sets[index].Cidrs, ",") {
			if !strings.Contains(addr, "/") {
				addr = utils.IPToCidr(addr)
			}
			prefix, err := netip.ParsePrefix(addr)
			if err != nil {
				return false, err
			}
			prefixes[i] = append(prefixes[i], prefix)
		}
	}
	if a == "" || b == "" {
		return true, nil
	}
	for _, x := range prefixes[0] {
		for _, y := range prefixes[1] {
			if x.Overlaps(y) {
				return true, nil
			}
		}
	}
	return false, nil
}
