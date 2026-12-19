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

package attack

import (
	"fmt"

	"github.com/spf13/cobra"
	"go.uber.org/fx"

	"github.com/chaos-mesh/chaosd/cmd/server"
	"github.com/chaos-mesh/chaosd/pkg/core"
)

func NewAttackCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "attack <subcommand>",
		Short: "Inject faults into the host or its services",
	}

	var uid string
	cmd.PersistentFlags().StringVar(&uid, "uid", "", "Experiment UUID (generated automatically if omitted)")
	cmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		// A separated boolean value (e.g. --fallocate false) is a positional argument.
		if len(args) != 0 {
			return fmt.Errorf("unexpected argument %q (use --flag=false for boolean flags)", args[0])
		}
		flags := cmd.Flags()
		for _, name := range []string{"duration", "path", "size", "percent", "method", "code", "file-name", "dir-name", "dns-server", "dns-domain-name", "dns-ip"} {
			if f := flags.Lookup(name); f != nil && f.Changed && f.Value.String() == "" {
				return fmt.Errorf("--%s must not be empty", name)
			}
		}
		if flags.Changed("uid") {
			return core.ValidateExperimentUID(uid)
		}
		return nil
	}

	cmd.AddCommand(
		NewProcessAttackCommand(&uid),
		NewNetworkAttackCommand(&uid),
		NewStressAttackCommand(&uid),
		NewDiskAttackCommand(&uid),
		NewHostAttackCommand(&uid),
		NewJVMAttackCommand(&uid),
		NewClockAttackCommand(&uid),
		NewKafkaAttackCommand(&uid),
		NewRedisAttackCommand(&uid),
		NewFileAttackCommand(&uid),
		NewHTTPAttackCommand(&uid),
		NewVMAttackCommand(&uid),
		NewUserDefinedCommand(&uid),
	)

	return cmd
}

func SetScheduleFlags(cmd *cobra.Command, conf *core.SchedulerConfig) {
	cmd.Flags().StringVar(&conf.Duration, "duration", "",
		"Optional positive I/O duration, e.g. 30s or 5m")
}

// Flag registration writes defaults into the bound fields. Give each subcommand
// its own options and copy persistent flags only after Cobra has parsed them.
func addAttackSubcommands[T any](parent *cobra.Command, newOptions func() *T, bindPersistent func(*T), commands ...func(fx.Option, *T) *cobra.Command) {
	for _, command := range commands {
		options := newOptions()
		dep := fx.Options(server.Module, fx.Provide(func() *T {
			bindPersistent(options)
			return options
		}))
		parent.AddCommand(command(dep, options))
	}
}
