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

package core

import (
	"testing"
	"time"

	"github.com/chaos-mesh/chaos-mesh/pkg/chaosdaemon/pb"
)

func TestNetworkDelayDurationValues(t *testing.T) {
	for _, tc := range []struct{ latency, jitter string }{
		{"1500ms", "250us"}, {"2h", "500ns"}, {"0s", "0s"},
	} {
		t.Run(tc.latency, func(t *testing.T) {
			command := &NetworkCommand{Latency: tc.latency, Jitter: tc.jitter, Correlation: "25"}
			spec := &DelaySpec{Latency: tc.latency, Jitter: tc.jitter, Correlation: "25"}
			for name, convert := range map[string]func() (*pb.Netem, error){"command": command.ToDelayNetem, "spec": spec.ToNetem} {
				t.Run(name, func(t *testing.T) {
					netem, err := convert()
					if err != nil {
						t.Fatal(err)
					}
					for field, pair := range map[string][2]string{"delay": {netem.Time, tc.latency}, "jitter": {netem.Jitter, tc.jitter}} {
						got, err := time.ParseDuration(pair[0])
						want, _ := time.ParseDuration(pair[1])
						if err != nil || got != want {
							t.Fatalf("%s=%q, want duration %q", field, pair[0], pair[1])
						}
					}
					if netem.DelayCorr != 25 {
						t.Fatalf("correlation=%v, want 25", netem.DelayCorr)
					}
				})
			}
		})
	}
}

func TestNetworkMergedDurationValues(t *testing.T) {
	netem, err := toNetem(&TcParameter{
		Delay: &DelaySpec{Latency: "2s", Jitter: "500us", Correlation: "25"},
		Loss:  &LossSpec{Loss: "10", Correlation: "50"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if netem.Time != "2s" || netem.Jitter != "500µs" || netem.Loss != 10 || netem.LossCorr != 50 || netem.DelayCorr != 25 {
		t.Fatalf("merged delay/loss=%v", netem)
	}
	for _, reversed := range []bool{false, true} {
		a := &pb.Netem{Time: "900ms", Jitter: "900us"}
		b := &pb.Netem{Time: "1s", Jitter: "1ms"}
		if reversed {
			a, b = b, a
		}
		merged := mergeNetem(a, b)
		if merged.Time != "1s" || merged.Jitter != "1ms" {
			t.Fatalf("reversed=%v: merged durations=%v", reversed, merged)
		}
	}
}

func TestBandwidthRatePreservesUnits(t *testing.T) {
	for _, rate := range []string{"7bps", "2kbps", "3mbps", "1gbps", "1tbps"} {
		t.Run(rate, func(t *testing.T) {
			tbf, err := (&BandwidthSpec{Rate: rate, Limit: 10000, Buffer: 1000}).ToTbf()
			if err != nil {
				t.Fatal(err)
			}
			if tbf.Rate != rate || tbf.Limit != 10000 || tbf.Buffer != 1000 {
				t.Fatalf("tbf=%v, want rate=%s limit=10000 buffer=1000", tbf, rate)
			}
		})
	}
}

func TestCompressNameCompatibility(t *testing.T) {
	const uid = "3c5528e1-4c32-4f80-983c-913ad7e860e2"
	for _, tc := range []struct {
		uid    string
		length int
		want   string
	}{
		{uid, 19, "3c552_e0172bc4fd04_"},
		{uid, 20, "3c552_e0172bc4fd046_"},
		{"abcde", 19, "abcde_"},
		{"abcdef", 20, "abcde_252f10c83610e_"},
	} {
		if got := compressName(tc.uid, tc.length); got != tc.want {
			t.Errorf("compressName(%q, %d) = %q, want %q", tc.uid, tc.length, got, tc.want)
		}
	}
}

func TestBandwidthPeakRatePair(t *testing.T) {
	peak, burst := uint64(32000000), uint32(1500)
	for _, tc := range []struct {
		peak      *uint64
		burst     *uint32
		wantPeak  uint64
		wantBurst uint32
	}{
		{&peak, &burst, peak, burst},
		{&peak, nil, 0, 0},
		{nil, &burst, 0, 0},
	} {
		spec := &BandwidthSpec{Rate: "3mbps", Limit: 10000, Buffer: 1000, Peakrate: tc.peak, Minburst: tc.burst}
		got, err := spec.ToTbf()
		if err != nil {
			t.Fatal(err)
		}
		if got.Rate != spec.Rate || got.Limit != spec.Limit || got.Buffer != spec.Buffer ||
			got.PeakRate != tc.wantPeak || got.MinBurst != tc.wantBurst {
			t.Errorf("ToTbf(%+v) = %v", spec, got)
		}
	}
}
