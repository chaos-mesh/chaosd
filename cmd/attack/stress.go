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
	"github.com/chaos-mesh/chaosd/pkg/server/chaosd"
	"github.com/chaos-mesh/chaosd/pkg/utils"
)

func stressDependencies(uid *string, options *core.StressCommand) fx.Option {
	return fx.Options(
		server.Module,
		fx.Provide(func() *core.StressCommand {
			options.UID = *uid
			return options
		}),
	)
}

func NewStressAttackCommand(uid *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stress <subcommand>",
		Short: "Generate CPU or memory stress",
	}

	cpu, mem := core.NewStressCommand(), core.NewStressCommand()
	cmd.AddCommand(
		NewStressCPUCommand(stressDependencies(uid, cpu), cpu),
		NewStressMemCommand(stressDependencies(uid, mem), mem),
	)

	return cmd
}

func NewStressCPUCommand(dep fx.Option, options *core.StressCommand) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cpu --load <percent> --workers <count>",
		Short: "Generate continuous CPU load",
		Run: func(*cobra.Command, []string) {
			options.Action = core.StressCPUAction
			utils.FxNewAppWithoutLog(dep, fx.Invoke(stressAttackF)).Run()
		},
	}

	cmd.Flags().IntVarP(&options.Load, "load", "l", 0, "CPU load percentage per worker, from 1 to 100")
	cmd.Flags().IntVarP(&options.Workers, "workers", "w", 0, "Number of CPU workers (must be nonzero)")
	_ = cmd.MarkFlagRequired("load")
	_ = cmd.MarkFlagRequired("workers")
	cmd.Flags().StringSliceVarP(&options.Options, "options", "o", []string{}, "Additional stress-ng options, separated by commas")

	return cmd
}

func NewStressMemCommand(dep fx.Option, options *core.StressCommand) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mem --size <size> [--workers <count>] [--time <duration>]",
		Short: "Allocate and hold memory",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			options.Action = core.StressMemAction
			utils.FxNewAppWithoutLog(dep, fx.Invoke(stressAttackF)).Run()
		},
	}

	cmd.Flags().IntVarP(&options.Workers, "workers", "w", core.DefaultMemoryWorkers, "Number of memory workers (must be positive)")
	cmd.Flags().StringVarP(&options.Size, "size", "s", "", "Fixed total memory across workers, e.g. 100MiB. Bare numbers are bytes.")
	_ = cmd.MarkFlagRequired("size")
	cmd.Flags().StringVar(&options.Time, "time", core.DefaultMemoryTime, "Time to reach the target size, e.g. 5s (0s allocates immediately)")

	// Recognize the old flag only to return a migration error.
	cmd.Flags().StringSliceVarP(&options.Options, "options", "o", nil, "")
	_ = cmd.Flags().MarkHidden("options")

	return cmd
}

func stressAttackF(chaos *chaosd.Server, options *core.StressCommand) {
	if err := options.Validate(); err != nil {
		utils.ExitWithError(utils.ExitBadArgs, err)
	}

	uid, err := chaos.ExecuteAttack(chaosd.StressAttack, options, core.CommandMode)
	if err != nil {
		utils.ExitWithError(utils.ExitError, err)
	}

	utils.NormalExit(fmt.Sprintf("Attack stress %s successfully, uid: %s", options.Action, uid))
}
