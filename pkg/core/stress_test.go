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

import "testing"

func TestMemoryStressInputs(t *testing.T) {
	for _, tc := range []struct {
		size, ramp string
		workers    int
	}{
		{"0MiB", "0s", 1}, {"-1M", "0s", 1}, {"1c", "0s", 1},
		{"1MiB1KiB", "0s", 1}, {"1", "0s", 2}, {"1M", "0s", -1},
		{"1M", "-5s", 1}, {"1M", "5", 1},
	} {
		cmd := StressCommand{Action: StressMemAction, Size: tc.size, Workers: tc.workers, Time: tc.ramp}
		if cmd.Validate() == nil {
			t.Errorf("accepted invalid memory stress: %+v", tc)
		}
	}
}
