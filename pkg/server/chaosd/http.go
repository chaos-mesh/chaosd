// Copyright 2022 Chaos Mesh Authors.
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
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pkg/errors"
	"github.com/shirou/gopsutil/v4/process"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type attackHTTP struct{}

var HTTPAttack AttackType = attackHTTP{}

func (attackHTTP) Attack(options core.AttackConfig, _ Environment) error {
	var attackConf *core.HTTPAttackConfig
	var ok bool
	if attackConf, ok = options.(*core.HTTPAttackConfig); !ok {
		return errors.New("AttackConfig -> *HTTPAttackConfig meet error")
	}

	if attackConf.Action == core.HTTPRequestAction {
		return attackHTTPRequest(attackConf)
	}

	config, err := json.Marshal(&attackConf.Config)
	if err != nil {
		return errors.Wrap(err, "applying HTTP attack")
	}
	attackConf.Logger.Info(string(config))
	req, err := http.NewRequest(http.MethodPut, "/", bytes.NewReader(config))
	if err != nil {
		return errors.Wrap(err, "create http request")
	}

	childStdin, parentWrite, err := openTproxyStdin()
	if err != nil {
		return errors.Wrap(err, "create tproxy stdin")
	}
	cmd := exec.Command("tproxy", "-i", "-vv")
	cmd.Stdin = childStdin
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		childStdin.Close()
		parentWrite.Close()
		return errors.Wrap(err, "create stdout pipe")
	}

	err = cmd.Start()
	childStdin.Close()
	if err != nil {
		parentWrite.Close()
		return errors.Wrapf(err, "start command `%s`", cmd.String())
	}

	body, err := configureTproxy(req, parentWrite, stdout)
	stdout.Close()
	if err != nil {
		// Give tproxy a chance to restore networking before forcing it to exit.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		timer := time.AfterFunc(2*time.Second, func() { _ = cmd.Process.Kill() })
		_ = cmd.Wait()
		timer.Stop()
		return err
	}

	attackConf.Logger.Info(string(body))
	attackConf.ProxyPID = cmd.Process.Pid
	// Reap tproxy in a long-lived server; the open FIFO keeps it alive after CLI exit.
	go func() { _ = cmd.Wait() }()
	return nil
}

// Interactive tproxy stops on EOF. Its own read-write FIFO keeps stdin open
// even after the Chaosd CLI exits. Only the child should retain a reader.
func openTproxyStdin() (*os.File, *os.File, error) {
	dir, err := os.MkdirTemp("", "chaosd-tproxy-*")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, "stdin")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		return nil, nil, err
	}
	childStdin, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	parentWrite, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		childStdin.Close()
		return nil, nil, err
	}
	return childStdin, parentWrite, nil
}

func configureTproxy(req *http.Request, stdin io.WriteCloser, stdout io.Reader) ([]byte, error) {
	err := req.Write(stdin)
	stdin.Close()
	if err != nil {
		return nil, errors.Wrap(err, "cannot request tproxy")
	}
	resp, err := http.ReadResponse(bufio.NewReader(stdout), req)
	if err != nil {
		return nil, errors.Wrap(err, "cannot read response")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot read response body, %s", resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("%s: %s", resp.Status, body)
	}
	return body, nil
}

func (attackHTTP) Recover(exp core.Experiment, _ Environment) error {
	config, err := exp.GetRequestCommand()
	if err != nil {
		return err
	}
	attack, ok := config.(*core.HTTPAttackConfig)
	if !ok {
		return errors.Errorf("AttackConfig -> *HTTPAttackConfig meet error")
	}

	if attack.Action == core.HTTPRequestAction {
		// Requests do not start a proxy.
		return nil
	}

	proc, err := process.NewProcess(int32(attack.ProxyPID))
	if err != nil {
		if errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return err
	}

	procName, err := proc.Name()
	if err != nil {
		if errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return errors.Wrapf(err, "unexpected error when proc.Name. process pid: %d", proc.Pid)
	}

	if !strings.Contains(procName, "tproxy") {
		attack.Logger.Info("the process %s:%d is not chaos-tproxy, please check and clear it manually\n", procName, attack.ProxyPID)
		return nil
	}

	if err := proc.Terminate(); err != nil {
		// The proxy exited after it was found, so there is nothing left to stop.
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}

		return errors.Wrapf(err, "terminate chaos-tproxy process %d", attack.ProxyPID)
	}
	return nil
}

func newHTTPAttackTransport(enableConnPool bool) *http.Transport {
	if !enableConnPool {
		// Preserve the default proxy and timeout settings without sharing connections.
		transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			transport = base.Clone()
		}
		transport.DisableKeepAlives = true
		return transport
	}
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 60 * time.Second,
		}).DialContext,
		MaxIdleConns:          100,
		IdleConnTimeout:       60 * time.Second,
		ExpectContinueTimeout: 30 * time.Second,
		MaxIdleConnsPerHost:   100,
	}
}

func attackHTTPRequest(attackConf *core.HTTPAttackConfig) error {
	client := &http.Client{Transport: newHTTPAttackTransport(attackConf.EnableConnPool)}
	defer client.CloseIdleConnections()
	for range attackConf.Count {
		resp, err := client.Get(attackConf.URL)
		if err != nil {
			return errors.Wrap(err, "HTTP request")
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return errors.Wrap(err, "read response body")
		}
		attackConf.Logger.Info("response body: " + string(data))
	}
	return nil
}
