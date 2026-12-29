// A static Linux client with no control plane, database, or listening socket.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/tolatolatop/devport/internal/slave"
)

func main() {
	path := flag.String("config", slave.DefaultConfig, "private slave JSON file")
	check := flag.Bool("check", false, "test Docker and master authentication and exit")
	flag.Parse()
	cfg, err := slave.Load(*path)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	if err = slave.Run(ctx, cfg, *check); err != nil {
		log.Print(err)
		// install.sh passes only these preflight codes back over SSH.
		switch {
		case errors.Is(err, slave.ErrDockerCheck):
			os.Exit(49)
		case errors.Is(err, slave.ErrMasterCheck):
			os.Exit(50)
		case errors.Is(err, slave.ErrUpgradeCheck):
			os.Exit(51)
		}
		os.Exit(1)
	}
}
