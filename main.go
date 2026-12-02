// Command lakeview-export downloads a customer's whole Lakeview library.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/sidis405/lakeview-export/internal/export"
	"github.com/sidis405/lakeview-export/internal/lakeview"
)

// version is set at release time with -ldflags "-X main.version=<tag>".
var version = "dev"

const usage = `usage: lakeview-export <command>

commands:
  download [flags]   download the whole library; run it again to resume
  verify [folder]    check the downloaded files against SHA256SUMS
  version            print the version

download flags:
  --to <folder>      where to put the export (default: lakeview-export)
  --renditions       also download the encoded Renditions (large; they can be rebuilt)
  --parallel <n>     files downloaded at once (default 4)
  --new              start a new export instead of resuming the saved one

environment:
  LAKEVIEW_TOKEN     an API token with the videos:read and operations:read abilities (required)
  LAKEVIEW_URL       the API address (default ` + lakeview.DefaultBaseURL + `)
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "download":
		return download(args[1:], stderr)
	case "verify":
		return verify(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintf(stdout, "lakeview-export %s\n", version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}

func download(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("download", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("to", "lakeview-export", "")
	renditions := flags.Bool("renditions", false, "")
	parallel := flags.Int("parallel", 4, "")
	fresh := flags.Bool("new", false, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "lakeview-export: download takes no folder name; use --to %s\n", flags.Arg(0))
		return 2
	}

	// The token is read from the environment only: a flag would show it in the process list
	// and the shell history.
	token := os.Getenv("LAKEVIEW_TOKEN")
	if token == "" {
		fmt.Fprintln(stderr, "lakeview-export: set LAKEVIEW_TOKEN to an API token with the videos:read and operations:read abilities")
		return 2
	}
	baseURL := os.Getenv("LAKEVIEW_URL")
	if baseURL == "" {
		baseURL = lakeview.DefaultBaseURL
	}
	client := lakeview.New(baseURL, token)
	client.UserAgent = "lakeview-export/" + version

	// Generated Assets carry the captions, so they always come; Renditions are opt-in.
	tiers := []string{"assets"}
	if *renditions {
		tiers = append(tiers, "renditions")
	}

	// Ctrl-C stops between bytes; the .part files and SHA256SUMS let the next run go on.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	_, err := export.Run(ctx, export.Options{
		Client:   client,
		Dir:      *dir,
		Tiers:    tiers,
		Parallel: *parallel,
		New:      *fresh,
		Log:      stderr,
	})
	if err != nil {
		fmt.Fprintf(stderr, "lakeview-export: %v\n", err)
		fmt.Fprintln(stderr, "Run the same command again to resume.")
		return 1
	}
	return 0
}

func verify(args []string, stdout, stderr io.Writer) int {
	dir := "lakeview-export"
	if len(args) > 0 {
		dir = args[0]
	}
	report, err := export.Verify(dir)
	if err != nil {
		fmt.Fprintf(stderr, "lakeview-export: %v\n", err)
		return 1
	}
	for _, p := range report.Problems {
		fmt.Fprintln(stdout, p)
	}
	fmt.Fprintf(stdout, "%d files checked, %d problems\n", report.Checked, len(report.Problems))
	if len(report.Problems) > 0 {
		return 1
	}
	return 0
}
