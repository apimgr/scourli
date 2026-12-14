package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/apimgr/search/src/api"
	"github.com/apimgr/search/src/config"
	"github.com/apimgr/search/src/server"
	"github.com/apimgr/search/src/swagger"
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
			fmt.Fprintln(stdout, "Usage: openapi-gen [-output PATH]")
			flags.SetOutput(stdout)
			flags.PrintDefaults()
			return 0
		}
		fmt.Fprintf(stderr, "openapi-gen: %v\nUsage: openapi-gen [-output PATH]\n", err)
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "openapi-gen: unexpected argument %q\nUsage: openapi-gen [-output PATH]\n", flags.Arg(0))
		return 2
	}

	routes := append(api.CanonicalRouteDefinitions(), server.CanonicalServerRouteDefinitions()...)
	data, err := swagger.GenerateJSON(config.DefaultServerConfig(), "https://generated.invalid", routes)
	if err != nil {
		fmt.Fprintf(stderr, "openapi-gen: generate OpenAPI spec: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*output, data, 0o644); err != nil {
		fmt.Fprintf(stderr, "openapi-gen: write OpenAPI spec %q: %v\n", *output, err)
		return 1
	}
	return 0
}
