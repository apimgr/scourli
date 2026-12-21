package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/apimgr/scourli/src/client/api"
	cmd "github.com/apimgr/scourli/src/client/command"
	clientupdate "github.com/apimgr/scourli/src/client/update"
)

func main() {
	cmd.SetBuildInfo(Version, CommitID, BuildEpoch, BuildDate, OfficialSite)
	cmd.SetRuntimeInitializer(InitCLIRuntime)
	cmd.SetAuditRecorder(RecordCLIAudit)
	cmd.SetResponseCacheProvider(func() api.ResponseCache { return Cache() })

	if err := cmd.ExecuteClientCLI(); err != nil {
		if errors.Is(err, clientupdate.ErrRestartStarted) {
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "%s %v\n", cmd.LocalizedCLIText("Error:"), err)
		os.Exit(cmd.ExitCodeForError(err))
	}
}
