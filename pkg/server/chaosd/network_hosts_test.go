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
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMapHosts(t *testing.T) {
	const original = "# db.test is a comment\n" +
		"127.0.0.1  localhost # db.test\n" +
		"192.0.2.1 api.db.test dbXtest\n" +
		"  192.0.2.2   db.test\talias1 alias2 # keep these\n" +
		"2001:db8::1\talias3 DB.TEST\n" +
		"192.0.2.3 db.test # keep comment\n" +
		"::1 localhost"
	const want = "# db.test is a comment\n" +
		"127.0.0.1  localhost # db.test\n" +
		"192.0.2.1 api.db.test dbXtest\n" +
		"192.0.2.2\talias1 alias2 # keep these\n" +
		"2001:db8::1\talias3\n" +
		"# keep comment\n" +
		"::1 localhost\n" +
		"2001:db8::2\tdb.test\n"
	got := mapHosts([]byte(original), "db.test", "2001:db8::2")
	require.Equal(t, want, string(got))
	require.Equal(t, want, string(mapHosts(got, "db.test", "2001:db8::2")))
	require.Equal(t, "# no newline\n192.0.2.3\tdb.test\n",
		string(mapHosts([]byte("# no newline"), "db.test", "192.0.2.3")))
}
