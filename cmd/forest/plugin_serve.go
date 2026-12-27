package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/spf13/cobra"
)

func newPluginServeCmd() *cobra.Command {
	var dir, addr string
	cmd := &cobra.Command{
		Use: "serve", Short: "Serve a read-only plugin registry with aggregate download counts",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dir == "" {
				return errors.New("choose --registry <local-directory>")
			}
			if _, _, err := net.SplitHostPort(addr); err != nil {
				return err
			}
			h, err := registry.NewHandler(dir)
			if err != nil {
				return err
			}
			defer h.Close()
			compact, _ := cmd.Flags().GetBool("json")
			if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
				return bpPrint(cmd, compact, map[string]any{"dry_run": true, "addr": addr, "registry": dir})
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			listener, err := net.Listen("tcp", addr)
			if err != nil {
				return err
			}
			defer listener.Close()
			if err := bpPrint(cmd, compact, map[string]any{"addr": listener.Addr().String(), "registry": dir}); err != nil {
				return err
			}
			srv := &http.Server{
				Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
				WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
			}
			done := make(chan error, 1)
			go func() { done <- srv.Serve(listener) }()
			select {
			case err := <-done:
				return err
			case <-ctx.Done():
				wait, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				return srv.Shutdown(wait)
			}
		},
	}
	cmd.Flags().StringVar(&dir, "registry", "", "Local directory populated by plugin publish or plugin export")
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:8787", "HTTP listen address. Put behind HTTPS for remote clients")
	return cmd
}
