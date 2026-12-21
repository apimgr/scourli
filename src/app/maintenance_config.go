package app

import (
	"errors"
	"fmt"
	"os"

	"github.com/apimgr/scourli/src/config"
)

func runMaintenanceConfig(action string) {
	if action != "show" {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.unknown_action", "action", "config "+action))
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.help_usage", "binary", processBinaryName()))
		exitFunc(2)
		return
	}

	cfg, err := config.LoadServerConfigFromFile(config.GetConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		cfg = config.DefaultServerConfig()
		cfg.ApplyRuntimeEnv(config.LoadRuntimeFromEnv())
		err = nil
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.setup_config_failed", "error", err))
		exitFunc(78)
		return
	}
	options := config.ProcessOptions{}
	if loadedServerConfig != nil {
		options = loadedServerConfig.Process
	}
	contents, err := config.RenderConfigWithSources(cfg, options)
	if err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.setup_config_failed", "error", err))
		exitFunc(1)
		return
	}
	if _, err := os.Stdout.Write(contents); err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.maintenance.setup_config_failed", "error", err))
		exitFunc(1)
	}
}
