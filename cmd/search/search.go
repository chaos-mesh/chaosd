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

package search

import (
	"fmt"
	"os"
	"time"

	"github.com/olekukonko/tablewriter"
	"github.com/olekukonko/tablewriter/renderer"
	"github.com/olekukonko/tablewriter/tw"
	"github.com/spf13/cobra"
	"go.uber.org/fx"

	"github.com/chaos-mesh/chaosd/cmd/server"
	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/server/chaosd"
	"github.com/chaos-mesh/chaosd/pkg/utils"
)

func NewSearchCommand() *cobra.Command {
	options := &core.SearchCommand{}
	dep := fx.Options(
		server.Module,
		fx.Provide(func() *core.SearchCommand {
			return options
		}),
	)

	cmd := &cobra.Command{
		Use:   "search [UID]",
		Short: "Find experiments by UID, status, or kind",
		Args:  cobra.MaximumNArgs(1),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				for _, name := range []string{"all", "status", "kind", "offset", "limit", "asc"} {
					if cmd.Flags().Changed(name) {
						return fmt.Errorf("unexpected argument %q with --%s (use --flag=false for boolean flags)", args[0], name)
					}
				}
			}
			return nil
		},
		Run: func(_ *cobra.Command, args []string) {
			if len(args) > 0 {
				options.UID = args[0]
			}
			utils.FxNewAppWithoutLog(dep, fx.Invoke(searchCommandFunc)).Run()
		},
	}

	cmd.Flags().BoolVarP(&options.All, "all", "A", false, "List experiments without filtering by status or kind")
	cmd.Flags().StringVarP(&options.Status, "status", "s", "", "Filter by status: created, success, error, scheduled, destroyed, or revoked")
	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Filter by kind: network, process, stress, disk, disk-server, host, jvm, clock, kafka, redis, file, http, vm, or userDefined")
	cmd.Flags().Uint32VarP(&options.Offset, "offset", "o", 0, "Number of matching experiments to skip")
	cmd.Flags().Uint32VarP(&options.Limit, "limit", "l", 0, "Maximum number of experiments to return; 0 means no limit")
	cmd.Flags().BoolVar(&options.Asc, "asc", false, "List oldest experiments first instead of newest first")

	return cmd
}

func searchCommandFunc(chaos *chaosd.Server, options *core.SearchCommand) {
	if err := options.Validate(); err != nil {
		utils.ExitWithError(utils.ExitBadArgs, err)
	}

	exps, err := chaos.Search(options)
	if err != nil {
		utils.ExitWithError(utils.ExitError, err)
	}

	table := tablewriter.NewTable(os.Stdout,
		tablewriter.WithRenderer(renderer.NewBlueprint(tw.Rendition{
			Borders:  tw.BorderNone,
			Symbols:  tw.NewSymbols(tw.StyleASCII),
			Settings: tw.Settings{Separators: tw.Separators{BetweenColumns: tw.Off}},
		})),
		tablewriter.WithRowAlignment(tw.AlignLeft),
	)
	table.Header("UID", "Kind", "Action", "Status", "Create Time", "Configuration")

	for _, exp := range exps {
		if err := table.Append([]string{
			exp.Uid, exp.Kind, exp.Action, exp.Status, exp.CreatedAt.Format(time.RFC3339), exp.RecoverCommand,
		}); err != nil {
			utils.ExitWithError(utils.ExitError, err)
		}
	}

	if err := table.Render(); err != nil {
		utils.ExitWithError(utils.ExitError, err)
	}

	utils.NormalExit("")
}
