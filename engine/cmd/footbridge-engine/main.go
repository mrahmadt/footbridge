// Command footbridge-engine is the Footbridge MCP engine.
//
//	footbridge-engine serve --support-dir DIR --bridge PATH
//	    Runs the engine for the Footbridge app. The parent process controls it
//	    over stdin/stdout with newline-delimited JSON; closing stdin stops it.
//
//	footbridge-engine stdio [--endpoint URL]
//	    Connects an MCP client that speaks stdio to the running engine. The
//	    client's API key is read from FOOTBRIDGE_API_KEY.
//
//	footbridge-engine version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/mrahmadt/footbridge/engine/internal/apps"
	"github.com/mrahmadt/footbridge/engine/internal/daemon"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/oauth"
	"github.com/mrahmadt/footbridge/engine/internal/remote"
	"github.com/mrahmadt/footbridge/engine/internal/webhooks"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.2.1-dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "footbridge-engine:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected a command: serve, stdio, or version")
	}
	mcpserver.Version = version
	switch args[0] {
	case "serve":
		return runServe(ctx, args[1:], stdin, stdout, stderr)
	case "stdio":
		return runStdio(ctx, args[1:], stdin, stdout, stderr)
	case "version", "--version":
		_, err := fmt.Fprintln(stdout, version)
		return err
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func defaultSupportDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "Application Support", "Footbridge"), nil
}

func runServe(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	supportDir := flags.String("support-dir", "", "private application-support directory")
	bridgePath := flags.String("bridge", "", "bundled native bridge executable")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("serve accepts no positional arguments")
	}
	if *supportDir == "" {
		dir, err := defaultSupportDir()
		if err != nil {
			return err
		}
		*supportDir = dir
	}
	bridge, err := native.NewBridge(*bridgePath)
	if err != nil {
		return err
	}
	logger := log.New(stderr, "", log.LstdFlags)
	// Dependencies log through slog; keep only errors and never request data.
	slog.SetDefault(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	engine, err := daemon.Open(daemon.Options{SupportDir: *supportDir, Bridge: bridge, Version: version, Logf: logger.Printf})
	if err != nil {
		return err
	}
	defer engine.Close()
	hooks, err := webhooks.New(webhooks.Options{
		Dir:      filepath.Join(*supportDir, "webhooks"),
		Identity: engine.Store(),
		Sealer:   engine.Sealer(),
		Bridge:   engine.Bridge(),
		Logf:     logger.Printf,
		Now:      engine.Now,

		WhatsAppVoice: engine.WhatsAppVoice(),
	})
	if err != nil {
		return fmt.Errorf("opening webhook storage: %w", err)
	}
	webhooks.Register(engine, hooks)
	authServer, err := oauth.New(oauth.Options{
		Path:     filepath.Join(*supportDir, "oauth.db"),
		Identity: engine.Store(),
		Now:      engine.Now,
		Logf:     logger.Printf,
	})
	if err != nil {
		return fmt.Errorf("opening OAuth storage: %w", err)
	}
	oauth.Register(engine, authServer)
	remote.Register(engine, remote.New(engine))
	engine.SetUI(apps.New())
	if err := engine.Start(ctx); err != nil {
		return err
	}
	logger.Printf("engine %s started (pid %d)", version, os.Getpid())
	err = engine.ServeControl(ctx, stdin, stdout)
	logger.Printf("engine stopping")
	return err
}
