package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/apimgr/scourli/src/app"
	"github.com/apimgr/scourli/src/config"
)

func main() {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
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
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
