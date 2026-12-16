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

package attack

import "testing"

func TestSubcommandDefaults(t *testing.T) {
	root := NewAttackCommand()
	for _, tc := range []struct{ group, action, flag, want string }{
		{"kafka", "fill", "size", "4096"},
		{"kafka", "flood", "size", "1024"},
		{"kafka", "fill", "config", "/etc/kafka/server.properties"},
		{"network", "down", "duration", ""},
		{"network", "flood", "duration", "99999999"},
		{"network", "flood", "parallel", "1"},
		{"http", "request", "count", "1"},
	} {
		cmd, _, err := root.Find([]string{tc.group, tc.action})
		if err != nil {
			t.Fatal(err)
		}
		flag := cmd.Flags().Lookup(tc.flag)
		// DefValue still shows the declared default when a sibling overwrites the bound value.
		if flag == nil || flag.Value.String() != tc.want {
			t.Errorf("%s --%s: got %v, want %q", cmd.CommandPath(), tc.flag, flag, tc.want)
		}
	}
}
