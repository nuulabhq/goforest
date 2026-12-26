package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nuulabhq/goforest/blueprint/services"
	"github.com/spf13/cobra"
)

func newSDKAuthCmd() *cobra.Command {
	group := &cobra.Command{Use: "auth", Short: "Provision or check shared SDK authentication"}
	group.AddCommand(&cobra.Command{Use: "mail-key", Short: "Print a new account mail encryption key for a secret store", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		var key [32]byte
		rand.Read(key[:])
		_, err := fmt.Fprintln(cmd.OutOrStdout(), base64.StdEncoding.EncodeToString(key[:]))
		return err
	}})
	for _, action := range []string{"migrate", "check", "cleanup"} {
		var plan, database string
		var limit int
		sub := &cobra.Command{Use: action, Args: cobra.NoArgs, Short: map[string]string{
			"migrate": "Create the configured session, account and account mail tables",
			"check":   "Probe the shared session store and check configured schemas without sending email",
			"cleanup": "Remove one bounded batch of expired SQL session records",
		}[action], RunE: func(cmd *cobra.Command, _ []string) error {
			driver := os.Getenv("FOREST_SESSION_DRIVER")
			if driver != "sql" && driver != "redis" {
				return errors.New("set FOREST_SESSION_DRIVER to sql or redis")
			}
			if database == "" && (driver == "sql" && os.Getenv("FOREST_SESSION_DATABASE") == "" || os.Getenv("FOREST_SDK_ACCOUNTS") == "sql" && os.Getenv("FOREST_ACCOUNT_DATABASE") == "") {
				doc, err := loadBP(plan)
				if err != nil {
					return err
				}
				database = doc.Database
			}
			backend, err := services.OpenAuthBackend(database)
			if err != nil {
				return err
			}
			defer backend.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			switch action {
			case "migrate":
				err = backend.AutoMigrate(ctx)
			case "check":
				err = backend.Ping(ctx)
			case "cleanup":
				store, ok := backend.Sessions.(*services.SQLSessionStore)
				if !ok {
					return errors.New("cleanup applies only to SQL sessions, Redis expires records automatically")
				}
				n, err := store.Cleanup(ctx, limit)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Removed %d expired session records\n", n)
				return err
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "SDK auth %s succeeded (%s sessions)\n", action, driver)
			return err
		}}
		sub.Flags().StringVar(&plan, "plan", "forest.yaml", "Blueprint used for the default database dialect")
		sub.Flags().StringVar(&database, "database", "", "Default database dialect instead of reading the plan (sqlite, postgres, mysql)")
		if action == "cleanup" {
			sub.Flags().IntVar(&limit, "limit", 1000, "Maximum expired records to remove (1-10000)")
		}
		group.AddCommand(sub)
	}
	return group
}
