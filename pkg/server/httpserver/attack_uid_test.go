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

package httpserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/server/chaosd"
	"github.com/chaos-mesh/chaosd/pkg/server/utils"
)

func TestAttackUID(t *testing.T) {
	original := chaosd.NetworkAttack
	mock := &captureAttack{}
	chaosd.NetworkAttack = mock
	t.Cleanup(func() { chaosd.NetworkAttack = original })
	router, server := newAttackTestServer(t)
	const path = "/api/attack/network"
	const attack = `{"action":"delay","device":"test0","latency":"10ms"`
	for _, field := range []string{
		`"uid":"demo"`,
		`"uid":"not-a-uuid","schedule":"@every 1h","duration":"1m"`,
	} {
		requestAttack(t, router, http.MethodPost, path, attack+","+field+"}", http.StatusBadRequest)
	}
	require.Nil(t, mock.delivered)
	require.Empty(t, server.chaos.Cron.Entries())
	records, err := server.exp.List(t.Context())
	require.NoError(t, err)
	require.Empty(t, records)

	for _, body := range []string{
		attack + "}",
		attack + `,"uid":""}`,
		attack + `,"uid":null}`,
	} {
		response := requestAttack(t, router, http.MethodPost, path, body, http.StatusOK)
		var result utils.Response
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
		require.NoError(t, uuid.Validate(result.UID))
		_, err = server.exp.FindByUid(t.Context(), result.UID)
		require.NoError(t, err)
	}
}
