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

func TestSearchScheduledStatus(t *testing.T) {
	if err := (SearchCommand{Status: Scheduled}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (SearchCommand{Status: "unknown"}).Validate(); err == nil {
		t.Fatal("unknown status accepted")
	}
}

func TestSearchUIDExclusivity(t *testing.T) {
	if err := (SearchCommand{UID: "exp-1"}).Validate(); err != nil {
		t.Fatalf("UID-only search rejected: %v", err)
	}
	for _, cmd := range []SearchCommand{
		{UID: "exp-1", All: true},
		{UID: "exp-1", Status: Success},
		{UID: "exp-1", Kind: NetworkAttack},
		{UID: "exp-1", Offset: 1},
		{UID: "exp-1", Limit: 5},
		{UID: "exp-1", Asc: true},
	} {
		if err := cmd.Validate(); err == nil {
			t.Errorf("accepted UID with extra filter/list option: %+v", cmd)
		}
	}
}
