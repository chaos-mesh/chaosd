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

package main

import (
	"errors"
	"flag"
	"net"
	"os"
	"syscall"
	"testing"
)

func TestParsePort(t *testing.T) {
	for _, args := range [][]string{{"-p=8080"}, {"-p", "8080"}, {"--port", "8080"}, {"--port=8080"}} {
		if port, err := parsePort(args); err != nil || port != "8080" {
			t.Errorf("%v: port=%q, err=%v", args, port, err)
		}
	}
	for _, help := range []string{"--help", "-h"} {
		if _, err := parsePort([]string{help}); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s: %v", help, err)
		}
	}
	if _, err := parsePort(nil); err == nil {
		t.Error("missing port accepted")
	}
}

func TestOccupyPort(t *testing.T) {
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	if err := occupyPort("0", stop); err != nil {
		t.Fatal(err)
	}
}

func TestPortInUse(t *testing.T) {
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan os.Signal)
	close(stop)
	if err := occupyPort(port, stop); err == nil {
		t.Error("occupied port accepted")
	}
}
