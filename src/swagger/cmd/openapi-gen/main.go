package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/server"
	"github.com/apimgr/scourli/src/swagger"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("openapi-gen", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	output := flags.String("output", "src/swagger/openapi.json", "path for the generated OpenAPI JSON artifact")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if _, writeErr := fmt.Fprintln(stdout, "Usage: openapi-gen [-output PATH]"); writeErr != nil {
				return 1
			}
			flags.SetOutput(stdout)
			flags.PrintDefaults()
			return 0
		}
		if _, writeErr := fmt.Fprintf(stderr, "openapi-gen: %v\nUsage: openapi-gen [-output PATH]\n", err); writeErr != nil {
			return 1
		}
		return 2
	}
	if flags.NArg() != 0 {
		if _, writeErr := fmt.Fprintf(stderr, "openapi-gen: unexpected argument %q\nUsage: openapi-gen [-output PATH]\n", flags.Arg(0)); writeErr != nil {
			return 1
		}
		return 2
	}

	routes := append(api.CanonicalRouteDefinitions(), server.CanonicalServerRouteDefinitions()...)
	data, err := swagger.GenerateJSON(config.DefaultServerConfig(), "https://generated.invalid", routes)
	if err != nil {
		if _, writeErr := fmt.Fprintf(stderr, "openapi-gen: generate OpenAPI spec: %v\n", err); writeErr != nil {
			return 1
		}
		return 1
	}
	if err := os.WriteFile(*output, data, 0o644); err != nil {
		if _, writeErr := fmt.Fprintf(stderr, "openapi-gen: write OpenAPI spec %q: %v\n", *output, err); writeErr != nil {
			return 1
		}
		return 1
	}
	return 0
}
