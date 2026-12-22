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

package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	port, err := parsePort(os.Args[1:])
	if err == nil {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
		err = occupyPort(port, stop)
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parsePort(args []string) (string, error) {
	flags := flag.NewFlagSet("PortOccupyTool", flag.ContinueOnError)
	var port string
	flags.StringVar(&port, "p", "", "port to occupy")
	flags.StringVar(&port, "port", "", "port to occupy")
	if err := flags.Parse(args); err != nil {
		return "", err
	}
	if port == "" {
		return "", errors.New("port is required")
	}
	return port, nil
}

func occupyPort(port string, stop <-chan os.Signal) error {
	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return err
	}
	<-stop
	return listener.Close()
}
