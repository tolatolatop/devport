package main

import (
	"fmt"
	"log"
	"os"

	"github.com/tolatolatop/devport/internal/app"
)

func main() {
	defer func() {
		if x := recover(); x != nil {
			log.Print(x)
			os.Exit(1)
		}
	}()
	if len(os.Args) == 1 {
		app.Serve(nil)
		return
	}
	if os.Args[1] == "serve" {
		app.Serve(os.Args[2:])
		return
	}
	if err := app.CLI(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
