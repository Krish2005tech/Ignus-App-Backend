package main

import (
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/spf13/cobra"
)

// Commands to run on the server, next to `server2 serve`.
func addCommands(pb *pocketbase.PocketBase) {
	add := func(use, short string, args cobra.PositionalArgs, run func(args []string) error) *cobra.Command {
		c := &cobra.Command{Use: use, Short: short, Args: args, SilenceUsage: true, RunE: func(_ *cobra.Command, a []string) error {
			if err := pb.RunAllMigrations(); err != nil {
				return err
			}
			return run(a)
		}}
		pb.RootCmd.AddCommand(c)
		return c
	}
	add("new-key", "Print a new random SERVER_KEY for .env", cobra.NoArgs, func([]string) error {
		fmt.Println(security.RandomString(48))
		return nil
	})
}
