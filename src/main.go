package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/scourli/src/app"
	"github.com/apimgr/scourli/src/config"
)

func main() {
	program := filepath.Base(os.Args[0])
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		if outputErr := writeMainError(os.Stderr, program, err); outputErr != nil {
			os.Exit(2)
		}
		var usageError interface{ UsageHint() string }
		if errors.As(err, &usageError) && usageError.UsageHint() != "" {
			fmt.Fprintln(os.Stderr, usageError.UsageHint())
		}
		os.Exit(2)
		return
	}
	cfg.Version = Version
	cfg.CommitID = CommitID
	cfg.BuildEpoch = BuildEpoch
	cfg.BuildDate = BuildDate
	cfg.OfficialSite = OfficialSite
	if err := app.Run(context.Background(), cfg); err != nil {
		if outputErr := writeMainError(os.Stderr, program, err); outputErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
}

func writeMainError(destination io.Writer, program string, err error) error {
	message := err.Error()
	prefix := program + ": "
	if !strings.HasPrefix(message, prefix) {
		message = prefix + message
	}
	_, writeErr := fmt.Fprintln(destination, message)
	return writeErr
}
