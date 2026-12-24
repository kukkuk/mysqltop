// mysqltop is a top-like monitor for MySQL 5.7, 8.0 and 8.4.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"mysqltop/internal/config"
	"mysqltop/internal/db"
	"mysqltop/internal/ui"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	home, _ := os.UserHomeDir()
	cfg, err := config.Load(os.Args[1:], config.Sources{Env: os.Getenv, Home: home, Stderr: os.Stderr})
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(config.Usage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mysqltop: %v\nTry 'mysqltop --help'.\n", err)
		return 2
	}
	if cfg.ShowVersion {
		fmt.Println("mysqltop", version)
		return 0
	}

	if cfg.PromptPassword {
		fmt.Fprint(os.Stderr, "Password: ")
		password, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mysqltop: reading password: %v\n", err)
			return 1
		}
		cfg.Password = string(password)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client, err := db.Open(ctx, db.Options{
		User:     cfg.User,
		Password: cfg.Password,
		Host:     cfg.Host,
		Port:     cfg.Port,
		Socket:   cfg.Socket,
		Database: cfg.Database,
		TLS:      cfg.TLS,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "mysqltop: cannot connect: %v\n", err)
		return 1
	}
	defer client.Close()

	opts := ui.Options{Delay: cfg.Delay, HideIdle: cfg.HideIdle, ViewOnly: cfg.ViewOnly}
	if cfg.Batch {
		out, err := ui.Snapshot(ctx, client, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mysqltop: %v\n", err)
			return 1
		}
		fmt.Print(out)
		return 0
	}

	if _, err := tea.NewProgram(ui.New(client, opts)).Run(); err != nil {
		fmt.Fprintf(os.Stderr, "mysqltop: %v\n", err)
		return 1
	}
	return 0
}
