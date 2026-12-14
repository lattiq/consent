// Command consent is the single binary: API server, migrations, config tooling,
// evidence tooling and key management. Run "consent help" for the commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// version and commit are set at build time:
// -ldflags "-X main.version=v0.1.0 -X main.commit=abc1234".
var (
	version = "dev"
	commit  = "unknown"
)

const usageText = `consent is the Consent Lifecycle Manager: one binary, one Postgres database.

Usage:
  consent <command> [flags]

Run the service
  serve                          run the API, the admin listener and the background jobs
  migrate                        apply database migrations (run before serve, as the schema owner)
  healthcheck                    probe /healthz on the local API listener; exit 0 if up

Configure
  config validate <file>         check a config file and render its notices offline
  config publish <file>          render and publish a new config version to a server

Evidence
  evidence export <principal>    download a signed evidence document from a server
  evidence verify <file>         verify an evidence document offline against a JWKS file
  checks verify <YYYY-MM-DD>     recompute a day's check-log digest and compare it with the chain

Keys
  keys create signing            generate the signing key, register its public half, print the private key (PEM)
  keys create api                create a system API key and print it once
  keys retire <kid>              retire a signing key
  keys revoke <id>               revoke an API key

  version                        print the version and the git commit it was built from

Every flag has an environment variable: --db-url is CONSENT_DB_URL, --metrics-addr is
CONSENT_METRICS_ADDR, and so on. A flag given on the command line wins.
Run "consent <command> -h" for the flags of one command.
`

func main() {
	os.Exit(execute())
}

// execute runs the command line and returns the process exit code.
func execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(os.Stderr, "consent:", err)
	return 1
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return errors.New("a command is required")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return nil
	case "version":
		fmt.Fprintf(stdout, "%s (%s)\n", version, commit)
		return nil
	case "serve":
		return serve(ctx, rest, stdout, stderr)
	case "migrate":
		return migrate(ctx, rest, stdout, stderr)
	case "healthcheck":
		return healthcheck(ctx, rest, stderr)
	case "config":
		return configCmd(ctx, rest, stdout, stderr)
	case "evidence":
		return evidenceCmd(ctx, rest, stdout, stderr)
	case "checks":
		return checksCmd(ctx, rest, stdout, stderr)
	case "keys":
		return keysCmd(ctx, rest, stdout, stderr)
	}
	fmt.Fprint(stderr, usageText)
	return fmt.Errorf("unknown command %q", cmd)
}

// subcommand returns the verb after a command group, and the arguments after it.
func subcommand(group string, args []string, verbs ...string) (verb string, rest []string, err error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		return "", nil, fmt.Errorf("usage: consent %s %v", group, verbs)
	}
	for _, v := range verbs {
		if args[0] == v {
			return v, args[1:], nil
		}
	}
	return "", nil, fmt.Errorf("unknown %s command %q (want one of %v)", group, args[0], verbs)
}
