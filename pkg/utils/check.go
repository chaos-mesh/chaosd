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

package utils

import (
	"net"
	"strconv"
	"strings"
)

func CheckPorts(p string) bool {
	if len(p) == 0 {
		return true
	}

	for port := range strings.SplitSeq(p, ",") {
		start, end, isRange := strings.Cut(port, ":")
		first, err := strconv.ParseUint(start, 10, 16)
		if err != nil {
			return false
		}
		if isRange {
			if last, err := strconv.ParseUint(end, 10, 16); err != nil || last < first {
				return false
			}
		}
	}
	return true
}

func CheckIPs(i string) bool {
	if len(i) == 0 {
		return true
	}

	for ip := range strings.SplitSeq(i, ",") {
		if !strings.Contains(ip, "/") {
			if net.ParseIP(ip) == nil {
				return false
			}
			continue
		}

		if _, _, err := net.ParseCIDR(ip); err != nil {
			return false
		}
	}

	return true
}

func CheckIPProtocols(p string) bool {
	if len(p) == 0 {
		return true
	}

	if p == "tcp" || p == "udp" || p == "icmp" || p == "all" {
		return true
	}

	return false
}

func CheckPercent(p string) bool {
	if len(p) == 0 {
		return true
	}

	v, err := strconv.ParseFloat(p, 32)
	return err == nil && v >= 0 && v <= 100
}
