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
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/scheduler"
	"github.com/chaos-mesh/chaosd/pkg/server/chaosd"
	"github.com/chaos-mesh/chaosd/pkg/server/utils"
	"github.com/chaos-mesh/chaosd/pkg/store/dbstore"
	"github.com/chaos-mesh/chaosd/pkg/store/experiment"
	"github.com/chaos-mesh/chaosd/pkg/store/network"
)

func newAttackRouter(t *testing.T) (*gin.Engine, core.ExperimentStore) {
	t.Helper()
	router, server := newAttackTestServer(t)
	return router, server.exp
}

func newAttackTestServer(t *testing.T) (*gin.Engine, *HttpServer) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "experiments.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	storage := &dbstore.DB{DB: db}
	store := experiment.NewStore(storage)
	runs := experiment.NewRunStore(storage)
	chaos := chaosd.NewServer(nil, store, runs, network.NewIPSetRuleStore(storage), network.NewIptablesRuleStore(storage),
		network.NewTCRuleStore(storage), nil, scheduler.NewScheduler(runs, store))
	router := gin.New()
	router.Use(utils.MWHandleErrors())
	server := NewServer(nil, chaos, store)
	server.handler(router)
	return router, server
}

func requestAttack(t *testing.T, router *gin.Engine, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != status {
		t.Fatalf("status %d, want %d: %s", response.Code, status, response.Body.String())
	}
	return response
}

type fileRouteAttack struct {
	delivered    core.FileCommand
	recovered    core.FileCommand
	recoverCalls int
}

func (f *fileRouteAttack) Attack(options core.AttackConfig, _ chaosd.Environment) error {
	command := options.(*core.FileCommand)
	f.delivered = *command
	if command.Action == core.FileModifyPrivilegeAction {
		command.OriginPrivilege = 640
	}
	return nil
}

func (f *fileRouteAttack) Recover(exp core.Experiment, _ chaosd.Environment) error {
	f.recoverCalls++
	return json.Unmarshal([]byte(exp.RecoverCommand), &f.recovered)
}

func TestRecoverAttackRouteRepeated(t *testing.T) {
	original := chaosd.FileAttack
	attack := &fileRouteAttack{}
	chaosd.FileAttack = attack
	t.Cleanup(func() { chaosd.FileAttack = original })
	router, store := newAttackRouter(t)

	uid := uuid.NewString()
	requestAttack(t, router, http.MethodPost, "/api/attack/file",
		fmt.Sprintf(`{"uid":%q,"action":"modify","file-name":"modified","privilege":600}`, uid), http.StatusOK)
	for range 2 {
		response := requestAttack(t, router, http.MethodDelete, "/api/attack/"+uid, "", http.StatusOK)
		var result utils.Response
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result != *utils.RecoverSuccessResponse(uid) {
			t.Fatalf("unexpected recovery response: %+v", result)
		}
		exp, err := store.FindByUid(context.Background(), uid)
		if err != nil {
			t.Fatal(err)
		}
		if exp.Status != core.Destroyed || attack.recoverCalls != 1 {
			t.Fatalf("status = %q, recovery calls = %d", exp.Status, attack.recoverCalls)
		}
	}
}

func TestFileAttackRoute(t *testing.T) {
	original := chaosd.FileAttack
	attack := &fileRouteAttack{}
	chaosd.FileAttack = attack
	t.Cleanup(func() { chaosd.FileAttack = original })
	router, _ := newAttackRouter(t)

	for _, body := range []string{"{", `{"action":"append","file-name":"file"}`} {
		requestAttack(t, router, http.MethodPost, "/api/attack/file", body, http.StatusBadRequest)
	}
	if attack.delivered.Action != "" {
		t.Fatalf("invalid request reached file attack: %+v", attack.delivered)
	}

	appendUID := uuid.NewString()
	response := requestAttack(t, router, http.MethodPost, "/api/attack/file",
		fmt.Sprintf(`{"uid":%q,"kind":"process","action":"append","file-name":"appended","data":"tail"}`, appendUID), http.StatusOK)
	var result utils.Response
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.UID != appendUID || attack.delivered.Kind != core.FileAttack || attack.delivered.Count != 1 {
		t.Fatalf("UID = %q, delivered = %#v", result.UID, attack.delivered)
	}

	modifyUID := uuid.NewString()
	requestAttack(t, router, http.MethodPost, "/api/attack/file",
		fmt.Sprintf(`{"uid":%q,"action":"modify","file-name":"modified","privilege":600}`, modifyUID), http.StatusOK)
	requestAttack(t, router, http.MethodDelete, "/api/attack/"+modifyUID, "", http.StatusOK)
	recovered := attack.recovered
	if recovered.UID != modifyUID || recovered.Kind != core.FileAttack || recovered.Action != core.FileModifyPrivilegeAction ||
		recovered.FileName != "modified" || recovered.Privilege != 600 || recovered.OriginPrivilege != 640 {
		t.Fatalf("recovery received wrong file command: %#v", recovered)
	}
}

type hostRouteManager struct {
	actions []string
	err     error
}

func (*hostRouteManager) Name() string { return "test" }

func (h *hostRouteManager) Shutdown() error {
	h.actions = append(h.actions, core.HostShutdownAction)
	return h.err
}

func (h *hostRouteManager) Reboot() error {
	h.actions = append(h.actions, core.HostRebootAction)
	return h.err
}

func TestHostAttackRoute(t *testing.T) {
	original := chaosd.Host
	host := &hostRouteManager{}
	chaosd.Host = host
	t.Cleanup(func() { chaosd.Host = original })
	router, store := newAttackRouter(t)

	for _, body := range []string{"{", `{"action":"unsupported"}`} {
		requestAttack(t, router, http.MethodPost, "/api/attack/host", body, http.StatusBadRequest)
	}
	if len(host.actions) != 0 {
		t.Fatalf("invalid request invoked host actions: %v", host.actions)
	}

	rebootUID := uuid.NewString()
	for _, tc := range []struct{ action, uid string }{
		{core.HostShutdownAction, uuid.NewString()},
		{core.HostRebootAction, rebootUID},
	} {
		action, uid := tc.action, tc.uid
		t.Run(action, func(t *testing.T) {
			host.actions = nil
			body := fmt.Sprintf(`{"action":%q,"uid":%q,"kind":"process"}`, action, uid)
			response := requestAttack(t, router, http.MethodPost, "/api/attack/host", body, http.StatusOK)
			var result utils.Response
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.UID != uid || len(host.actions) != 1 || host.actions[0] != action {
				t.Fatalf("UID = %q, host actions = %v, want %q", result.UID, host.actions, action)
			}
			exp, err := store.FindByUid(context.Background(), uid)
			if err != nil {
				t.Fatal(err)
			}
			if exp.Kind != core.HostAttack {
				t.Fatalf("persisted kind = %q, want host", exp.Kind)
			}
		})
	}

	response := requestAttack(t, router, http.MethodDelete, "/api/attack/"+rebootUID, "", http.StatusInternalServerError)
	if !strings.Contains(response.Body.String(), "non_recoverable_attack") {
		t.Fatalf("missing non-recoverable error: %s", response.Body.String())
	}
	exp, err := store.FindByUid(context.Background(), rebootUID)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Status != core.Success || len(host.actions) != 1 {
		t.Fatalf("failed recovery changed status %q or invoked host actions %v", exp.Status, host.actions)
	}

	host.err = errors.New("host backend failed")
	requestAttack(t, router, http.MethodPost, "/api/attack/host",
		fmt.Sprintf(`{"uid":%q,"action":"shutdown"}`, uuid.NewString()), http.StatusInternalServerError)
}

func TestStressAttackRoute(t *testing.T) {
	original := chaosd.StressAttack
	attack := &captureAttack{}
	chaosd.StressAttack = attack
	t.Cleanup(func() { chaosd.StressAttack = original })
	router, _ := newAttackRouter(t)
	const path = "/api/attack/stress"

	for _, body := range []string{
		`{"action":"mem"}`,
		`{"action":"mem","size":"0MiB"}`,
		`{"action":"mem","size":"-1M"}`,
		`{"action":"mem","size":"1c"}`,
		`{"action":"mem","size":"1MiB1KiB"}`,
		`{"action":"mem","size":"1 MiB"}`,
		`{"action":"mem","size":"12.5%"}`,
		`{"action":"mem","size":"100MiB","time":""}`,
		`{"action":"mem","size":"100MiB","time":"-5s"}`,
		`{"action":"mem","size":"100MiB","time":"5"}`,
		`{"action":"mem","size":"100MiB","options":[]}`,
		`{"action":"mem","size":"1M","workers":-1}`,
		`{"action":"mem","size":"100MiB","workers":0}`,
		`{"action":"mem","size":"1","workers":2}`,
		`{"action":"cpu","workers":1}`,
		`{"action":"cpu","load":50}`,
		`{"action":"cpu","workers":0,"load":50}`,
		`{"action":"cpu","workers":1,"load":-1}`,
		`{"action":"cpu","workers":1,"load":0}`,
		`{"action":"cpu","workers":1,"load":101}`,
	} {
		requestAttack(t, router, http.MethodPost, path, body, http.StatusBadRequest)
	}

	response := requestAttack(t, router, http.MethodPost, path,
		`{"action":"mem","size":"100MiB","options":["--time 5s"]}`, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), "Use size, workers and time") {
		t.Errorf("missing options migration hint: %s", response.Body)
	}

	for _, tc := range []struct {
		body          string
		load, workers int
		size, ramp    string
	}{
		{`{"action":"cpu","workers":1,"load":1,"options":["--cpu-method sqrt"]}`, 1, 1, "", ""},
		{`{"kind":"process","action":"cpu","workers":-1,"load":100}`, 100, -1, "", ""},
		{`{"action":"mem","size":"100MiB"}`, 0, 1, "100MiB", "0s"},
		{`{"action":"mem","size":"1024"}`, 0, 1, "1024", "0s"},
		{`{"action":"mem","size":"1024B","time":"0s"}`, 0, 1, "1024B", "0s"},
		{`{"action":"mem","size":"1M"}`, 0, 1, "1M", "0s"},
		{`{"action":"mem","size":" 100MiB ","workers":2,"time":" 5s "}`, 0, 2, "100MiB", "5s"},
	} {
		requestAttack(t, router, http.MethodPost, path, tc.body, http.StatusOK)
		if got := attack.delivered.(*core.StressCommand); got.AttackKind() != core.StressAttack || got.Load != tc.load || got.Workers != tc.workers || got.Size != tc.size || got.Time != tc.ramp {
			t.Errorf("%s: got kind=%q load=%d workers=%d size=%q time=%q", tc.body, got.AttackKind(), got.Load, got.Workers, got.Size, got.Time)
		}
	}
}

type captureAttack struct {
	delivered core.AttackConfig
}

func (a *captureAttack) Attack(options core.AttackConfig, _ chaosd.Environment) error {
	a.delivered = options
	return nil
}

func (*captureAttack) Recover(core.Experiment, chaosd.Environment) error { return nil }

func TestAttackInputRoutes(t *testing.T) {
	attack := &captureAttack{}
	for _, target := range []*chaosd.AttackType{
		&chaosd.ProcessAttack, &chaosd.NetworkAttack, &chaosd.DiskServerAttack,
		&chaosd.JVMAttack, &chaosd.KafkaAttack, &chaosd.RedisAttack, &chaosd.VMAttack,
		&chaosd.FileAttack, &chaosd.HTTPAttack, &chaosd.ClockAttack, &chaosd.UserDefinedAttack,
	} {
		original := *target
		*target = attack
		t.Cleanup(func() { *target = original })
	}
	router, _ := newAttackRouter(t)
	const flood = `{"action":"flood","ip-address":"127.0.0.1","port":"5001","duration":"10","rate":" 10M, 1M "`
	const bandwidth = `{"action":"bandwidth","device":"eth0","rate":" 10Mbps ","limit":1,"buffer":1`
	write := fmt.Sprintf(`{"action":"write-payload","path":%q,"size":"1M"`, t.TempDir())
	sentinelConf := filepath.Join(t.TempDir(), "sentinel.conf")
	if err := os.WriteFile(sentinelConf, []byte("port 26379\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, body string }{
		{"network", `{"action":"dns","dns-domain-name":"example.test"}`},
		{"network", `{"action":"dns","dns-ip":"192.0.2.1","dns-server":"192.0.2.2"}`},
		{"network", `{"action":"dns"}`},
		{"network", `{"action":"dns","dns-server":"192.0.2.1","dns-domain-name":""}`},
		{"network", `{"action":"dns","dns-server":"192.0.2.1","dns-ip":""}`},
		{"network", `{"action":"dns","dns-domain-name":"db.test","dns-ip":"192.0.2.1","dns-server":""}`},
		{"network", `{"action":"dns","dns-server":"192.0.2.1,192.0.2.2"}`},
		{"network", `{"action":"dns","dns-server":"192.0.2.0/24"}`},
		{"network", `{"action":"dns","dns-domain-name":"db.test","dns-ip":"192.0.2.0/24"}`},
		{"network", `{"action":"dns","dns-domain-name":"db.test other.test","dns-ip":"192.0.2.1"}`},
		{"network", `{"action":"dns","dns-domain-name":"db.test\nother.test","dns-ip":"192.0.2.1"}`},
		{"network", `{"action":"dns","dns-domain-name":"db.test#comment","dns-ip":"192.0.2.1"}`},
		{"network", flood + `,"parallel":0}`},
		{"network", `{"action":"flood","ip-address":"127.0.0.1","port":"5001","rate":"1m"}`},
		{"network", `{"action":"flood","ip-address":"127.0.0.1","port":"5001","rate":"0","duration":"1s"}`},
		{"network", `{"action":"down","device":"eth0","schedule":"  ","duration":"1s"}`},
		{"network", `{"action":"down","device":"eth0","duration":"-1"}`},
		{"network", `{"action":"delay","device":"eth0","latency":"1s","source-port":"-1","ip-protocol":"tcp"}`},
		{"redis", `{"action":"cacheLimit","addr":"localhost:6379","cacheSize":"-1"}`},
		{"network", `{"action":"down","device":"eth0","duration":"abc"}`},
		{"network", `{"action":"loss","device":"eth0","percent":"NaN","correlation":"0"}`},
		{"network", `{"action":"delay","device":"eth0","latency":" "}`},
		{"network", `{"action":"delay","device":"eth0","latency":"-1ms"}`},
		{"network", `{"action":"delay","device":"eth0","latency":"1s","jitter":"-1ms"}`},
		{"http", `{"action":"request","url":"http://example.test","count":1,"schedule":" "}`},
		{"http", `{"action":"delay","target":"Request","proxy_ports":[80],"delay":"-1ms"}`},
		{"http", `{"action":"delay","target":"Request","proxy_ports":[80],"delay":"500ms","schedule":"* * * * *"}`},
		{"clock", fmt.Sprintf(`{"pid":%d,"time-offset":"-1s","schedule":"* * * * *"}`, os.Getpid())},
		{"jvm", `{"action":"latency","pid":42,"class":"C","method":"m","latency":"invalid"}`},
		{"network", `{"action":"bandwidth","rate":"1mbps","limit":1,"buffer":1}`},
		{"network", bandwidth + `,"ip-address":"not-an-ip"}`},
		{"network", bandwidth + `,"ip-address":" "}`},
		{"network", `{"action":"delay","device":"eth0","latency":"1s","ip-protocol":" "}`},
		{"redis", `{"action":"expiration","addr":"localhost:6379","expiration":"5s","option":" "}`},
		{"http", `{"action":"abort","target":"Response","proxy_ports":[80],"code":" "}`},
		{"network", bandwidth + `,"peakrate":1}`},
		{"network", bandwidth + `,"minburst":1}`},
		{"disk", write + `,"payload-process-num":0}`},
		{"disk", write + `,"payload-process-num":256}`},
		{"disk", `{"action":"write-payload","size":"1c","payload-process-num":2}`},
		{"jvm", `{"action":"gc","pid":-1}`},
		{"jvm", `{"action":"return","pid":42,"class":"C","method":"m","name":" "}`},
		{"redis", `{"action":"stop","addr":"localhost:26379"}`},
		{"redis", `{"action":"restart","addr":"localhost:26379","conf":"missing.conf"}`},
		{"vm", `{}`},
		{"file", `{"action":"create","file-name":"a","dir-name":"b"}`},
		{"file", `{"action":"delete","file-name":"a","dir-name":"b"}`},
		{"file", `{"action":"modify","file-name":"a","privilege":688}`},
		{"file", `{"action":"append","file-name":"a","data":"x","count":-1}`},
		{"file", `{"action":"append","file-name":"a","data":"x","count":0}`},
		{"file", `{"action":"replace","file-name":"a","origin-string":"x","dest-string":"y","line":-1}`},
		{"http", `null`},
		{"jvm", `{"action":"gc","pid":42,"port":null}`},
		{"http", `{"action":"delay","target":"Request","proxy_ports":[80],"delay":"1s","path":""}`},
		{"network", `{"action":"delay","device":"eth0","latency":"1s","duration":""}`},
	} {
		t.Run(tc.kind+"/"+tc.body, func(t *testing.T) {
			attack.delivered = nil
			requestAttack(t, router, http.MethodPost, "/api/attack/"+tc.kind, tc.body, http.StatusBadRequest)
			if attack.delivered != nil {
				t.Fatalf("invalid input reached dispatch: %+v", attack.delivered)
			}
		})
	}
	post := func(kind, body string) core.AttackConfig {
		t.Helper()
		attack.delivered = nil
		requestAttack(t, router, http.MethodPost, "/api/attack/"+kind, body, http.StatusOK)
		return attack.delivered
	}
	if cmd := post("network", `{"action":"dns","dns-domain-name":"example.test","dns-ip":"192.0.2.1"}`).(*core.NetworkCommand); cmd.DNSServer != "" {
		t.Errorf("hosts mapping also set DNS server %q", cmd.DNSServer)
	}
	if cmd := post("network", flood+"}").(*core.NetworkCommand); cmd.Parallel != 1 || cmd.Rate != "10M, 1M" {
		t.Errorf("parallel = %d, rate = %q", cmd.Parallel, cmd.Rate)
	}
	delayCmd := post("network", `{"kind":"stress","action":"delay","device":" eth0 ","latency":"1s","jitter":"0s","hostname":" db,cache ","ip-protocol":" tcp ","accept-tcp-flags":" SYN,ACK SYN "}`).(*core.NetworkCommand)
	if delayCmd.AttackKind() != core.NetworkAttack || delayCmd.Device != "eth0" || delayCmd.IPProtocol != "tcp" || delayCmd.Hostname != "db,cache" || delayCmd.AcceptTCPFlags != "SYN,ACK SYN" {
		t.Errorf("unexpected network delay command: %+v", delayCmd)
	}
	redis := post("redis", `{"action":"expiration","addr":"/tmp/my redis.sock ","key":" ","expiration":" 5s ","option":" NX "}`).(*core.RedisCommand)
	if redis.Addr != "/tmp/my redis.sock " || redis.Key != " " || redis.Expiration != "5s" || redis.Option != "NX" {
		t.Errorf("addr=%q key=%q expiration=%q option=%q", redis.Addr, redis.Key, redis.Expiration, redis.Option)
	}
	delay := post("http", `{"action":"delay","target":"Request","proxy_ports":[80],"delay":"1.5s"}`).(*core.HTTPAttackConfig)
	if got := delay.Config.Rules[0].Actions.Delay; got == nil || *got != "1500ms" {
		t.Errorf("proxy delay = %v", got)
	}
	reqOpt := core.NewHTTPAttackOption()
	reqOpt.Action, reqOpt.URL, reqOpt.Count = core.HTTPRequestAction, "http://example.test", 1
	reqBody, err := json.Marshal(reqOpt)
	if err != nil {
		t.Fatal(err)
	}
	post("http", string(reqBody))
	if cmd := post("network", bandwidth+"}").(*core.NetworkCommand); cmd.Rate != "10Mbps" {
		t.Errorf("bandwidth rate = %q", cmd.Rate)
	}
	post("network", bandwidth+`,"peakrate":10,"minburst":1}`)
	if cmd := post("disk", write+"}").(*core.DiskAttackConfig); cmd.Kind != core.DiskServerAttack || len(*cmd.DdOptions) != 2 {
		t.Errorf("expected one worker and remainder for disk-server: %+v", cmd)
	}
	if cmd := post("jvm", `{"action":"gc","pid":42}`).(*core.JVMCommand); cmd.Port != 9288 {
		t.Errorf("port = %d", cmd.Port)
	}
	if cmd := post("file", `{"action":"append","file-name":"a","data":"x"}`).(*core.FileCommand); cmd.Count != 1 {
		t.Errorf("count = %d", cmd.Count)
	}
	post("file", `{"action":"replace","file-name":"a","origin-string":"x","dest-string":"y","line":0}`)
	for _, latency := range []string{"1500", `" 1.5s "`} {
		cmd := post("jvm", `{"action":"latency","pid":42,"class":"C","method":"m","latency":`+latency+"}").(*core.JVMCommand)
		if cmd.LatencyDuration != 1500 || !strings.Contains(cmd.RecoverData(), `"latency":1500`) {
			t.Errorf("latency %s: %s", latency, cmd.RecoverData())
		}
	}
	post("jvm", `{"action":"return","pid":42,"class":"Example","method":"sendEmail"}`)
	post("vm", `{"vm-name":"test"}`)
	if cmd := post("redis", `{"action":"cacheLimit","addr":"localhost:6379","cacheSize":"0"}`).(*core.RedisCommand); cmd.FlushConfig {
		t.Error("cacheLimit unexpectedly defaulted flushConfig to true")
	}
	post("redis", `{"action":"cacheLimit","addr":"localhost:6379","percent":"125%"}`)
	for _, action := range []string{core.RedisSentinelStopAction, core.RedisSentinelRestartAction} {
		cmd := post("redis", fmt.Sprintf(`{"action":%q,"addr":"localhost:26379","conf":%q}`, action, sentinelConf)).(*core.RedisCommand)
		if !cmd.FlushConfig {
			t.Errorf("redis %s did not default flushConfig to true", action)
		}
		cmd = post("redis", fmt.Sprintf(`{"action":%q,"addr":"localhost:26379","conf":%q,"flushConfig":false}`, action, sentinelConf)).(*core.RedisCommand)
		if cmd.FlushConfig {
			t.Errorf("redis %s overrode explicit flushConfig=false", action)
		}
	}
	for _, tc := range []struct{ route, body, wantKind string }{
		{"process", `{"kind":"stress","process":"1","signal":9}`, core.ProcessAttack},
		{"disk", write + `,"kind":"process"}`, core.DiskServerAttack},
		{"clock", fmt.Sprintf(`{"kind":"process","pid":%d,"time-offset":"1s"}`, os.Getpid()), core.ClockAttack},
		{"http", `{"kind":"process","action":"request","url":"http://example.test","count":1}`, core.HTTPAttack},
		{"jvm", `{"kind":"process","action":"gc","pid":42}`, core.JVMAttack},
		{"kafka", `{"kind":"process","topic":"orders","action":"flood","host":"broker","port":9092,"messageSize":128,"threads":1}`, core.KafkaAttack},
		{"vm", `{"kind":"process","vm-name":"test"}`, core.VMAttack},
		{"redis", `{"kind":"process","action":"cacheLimit","addr":"localhost:6379","cacheSize":"0"}`, core.RedisAttack},
		{"user_defined", `{"kind":"process","attackCmd":"true","recoverCmd":"true"}`, core.UserDefinedAttack},
	} {
		if got := post(tc.route, tc.body).AttackKind(); got != tc.wantKind {
			t.Errorf("%s route dispatched as %q, want %q", tc.route, got, tc.wantKind)
		}
	}
}

func TestNetworkTCDeviceConflict(t *testing.T) {
	router, store := newAttackRouter(t)
	exp := &core.Experiment{Uid: uuid.NewString(), Status: core.Success, Kind: core.NetworkAttack, Action: core.NetworkLossAction}
	if err := store.Set(t.Context(), exp); err != nil {
		t.Fatal(err)
	}
	rule := &core.TCRule{
		Experiment: exp.Uid, Device: "test1", Type: "NETEM", Protocal: "tcp",
		TC: `{"loss":{"loss":"1","correlation":"0"}}`,
	}
	if err := store.SaveNetworkRules(t.Context(), exp.Uid, &core.NetworkRuleChange{TC: rule}); err != nil {
		t.Fatal(err)
	}
	body := `{"action":"delay","device":"test2","latency":"10ms","ip-protocol":"tcp"}`
	response := requestAttack(t, router, http.MethodPost, "/api/attack/network", body, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), "cannot combine filtered traffic control") {
		t.Fatal(response.Body.String())
	}
}

func TestNetworkUIDConflict(t *testing.T) {
	router, _ := newAttackRouter(t)
	body := fmt.Sprintf(`{"uid":%q,"action":"delay","device":"test0","latency":"10ms","schedule":"@every 1h","duration":"1m"}`, uuid.NewString())
	requestAttack(t, router, http.MethodPost, "/api/attack/network", body, http.StatusOK)
	response := requestAttack(t, router, http.MethodPost, "/api/attack/network", body, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), "already in use") {
		t.Fatal(response.Body.String())
	}
}

func TestScheduledFloodRoute(t *testing.T) {
	original := chaosd.NetworkAttack
	attack := &captureAttack{}
	chaosd.NetworkAttack = attack
	t.Cleanup(func() { chaosd.NetworkAttack = original })
	router, store := newAttackRouter(t)
	uid := uuid.NewString()
	requestAttack(t, router, http.MethodPost, "/api/attack/network",
		fmt.Sprintf(`{"uid":%q,"action":"flood","ip-address":"127.0.0.1","port":"5001","rate":"10M","schedule":" @every 1h ","duration":" 1m "}`, uid), http.StatusOK)
	exp, err := store.FindByUid(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Status != core.Scheduled || attack.delivered != nil {
		t.Fatalf("status = %s, immediate attack = %v", exp.Status, attack.delivered)
	}
	cfg, err := exp.GetRequestCommand()
	if err != nil {
		t.Fatal(err)
	}
	flood := cfg.(*core.NetworkCommand)
	seconds, err := flood.IperfDuration()
	if err != nil || seconds != "60" || flood.Duration != "1m" || flood.Schedule != "@every 1h" {
		t.Errorf("iperf seconds=%q duration=%q schedule=%q error=%v", seconds, flood.Duration, flood.Schedule, err)
	}
}

func TestRedisCacheLimitPercentHTTP400(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	configSetSeen := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				for {
					args, err := readRESPCommand(r)
					if err != nil || len(args) == 0 {
						return
					}
					switch strings.ToUpper(args[0]) {
					case "HELLO":
						_, _ = io.WriteString(c, "-ERR unknown command\r\n")
					case "CLIENT":
						_, _ = io.WriteString(c, "+OK\r\n")
					case "PING":
						_, _ = io.WriteString(c, "+PONG\r\n")
					case "CONFIG":
						if len(args) > 1 && strings.EqualFold(args[1], "SET") {
							select {
							case configSetSeen <- struct{}{}:
							default:
							}
							_, _ = io.WriteString(c, "+OK\r\n")
						} else {
							_, _ = io.WriteString(c, "*2\r\n$9\r\nmaxmemory\r\n$1\r\n0\r\n")
						}
					default:
						_, _ = io.WriteString(c, "-ERR unexpected command\r\n")
					}
				}
			}(conn)
		}
	}()

	router, _ := newAttackRouter(t)
	body := fmt.Sprintf(`{"action":"cacheLimit","addr":%q,"percent":"50%%"}`, ln.Addr().String())
	response := requestAttack(t, router, http.MethodPost, "/api/attack/redis", body, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), "at least one byte") {
		t.Fatal(response.Body.String())
	}
	select {
	case <-configSetSeen:
		t.Fatal("CONFIG SET was unexpectedly sent for an invalid percentage limit")
	default:
	}
}

func readRESPCommand(r *bufio.Reader) ([]string, error) {
	header, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	header = strings.TrimSuffix(strings.TrimSuffix(header, "\n"), "\r")
	if !strings.HasPrefix(header, "*") {
		return nil, fmt.Errorf("unexpected RESP header %q", header)
	}
	count, err := strconv.Atoi(header[1:])
	if err != nil || count < 0 {
		return nil, fmt.Errorf("invalid RESP array length %q", header)
	}
	args := make([]string, count)
	for i := range count {
		lenLine, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		lenLine = strings.TrimSuffix(strings.TrimSuffix(lenLine, "\n"), "\r")
		if !strings.HasPrefix(lenLine, "$") {
			return nil, fmt.Errorf("unexpected RESP bulk header %q", lenLine)
		}
		size, err := strconv.Atoi(lenLine[1:])
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid RESP bulk length %q", lenLine)
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args[i] = string(buf[:size])
	}
	return args, nil
}
