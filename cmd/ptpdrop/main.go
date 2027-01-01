package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	cli "github.com/urfave/cli/v3"
	"oddparts.dev/ptpdrop/internal/app"
)

var version = "dev"

func buildVersion() string {
	if version != "dev" && version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				short := s.Value
				if len(short) > 12 {
					short = short[:12]
				}
				return "dev-" + short
			}
		}
	}
	return "dev"
}

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		// First signal cancels context for a clean session close; a second forces exit.
		cancel()
		s2 := <-sigs
		code := 130
		if s2 == syscall.SIGTERM {
			code = 143
		}
		os.Exit(code)
	}()
	defer signal.Stop(sigs)
	os.Exit(runCLI(ctx, os.Args, os.Stdout, os.Stderr))
}

func runCLI(ctx context.Context, args []string, out, errOut io.Writer) int {
	ver := buildVersion()
	app.Version = ver
	cfgFlag := &cli.StringFlag{
		Name:    "config",
		Aliases: []string{"c"},
		Value:   "/etc/ptpdrop/config.toml",
		Usage:   "path to TOML config `FILE`",
	}

	root := &cli.Command{
		Name:      "ptpdrop",
		Usage:     "unattended Canon Wi-Fi photo downloader",
		Version:   ver,
		Writer:    out,
		ErrWriter: errOut,
		Commands: []*cli.Command{
			{
				Name:  "run",
				Usage: "run the permanent upload service in foreground (for Quadlet/systemd)",
				Flags: []cli.Flag{
					cfgFlag,
					&cli.StringFlag{Name: "log-level", Value: "info", Usage: "log level (`debug|info|warn|error`)"},
					&cli.StringFlag{Name: "log-format", Value: "text", Usage: "log format (`text|json`)"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return app.Run(ctx, app.RunOptions{
						ConfigPath: cmd.String("config"),
						LogLevel:   cmd.String("log-level"),
						LogFormat:  cmd.String("log-format"),
					}, errOut)
				},
			},
			{
				Name:  "pull",
				Usage: "pull a batch of new photos once and exit",
				Flags: []cli.Flag{
					cfgFlag,
					&cli.StringFlag{Name: "camera", Usage: "camera name `NAME` from config"},
					&cli.BoolFlag{Name: "all", Usage: "pull all configured cameras"},
					&cli.BoolFlag{Name: "force", Usage: "include files already in upload history (never overwrites existing files)"},
					&cli.BoolFlag{Name: "json", Usage: "print batch summary as JSON"},
					&cli.DurationFlag{Name: "timeout", Value: 10 * time.Minute, Usage: "maximum total time to wait (`DURATION`)"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return app.Pull(ctx, app.PullOptions{
						ConfigPath: cmd.String("config"),
						Camera:     cmd.String("camera"),
						All:        cmd.Bool("all"),
						Force:      cmd.Bool("force"),
						JSON:       cmd.Bool("json"),
						Timeout:    cmd.Duration("timeout"),
					}, out, errOut)
				},
			},
			{
				Name:  "probe",
				Usage: "read-only camera capability probe (JSON report; requires exclusive camera lock)",
				Flags: []cli.Flag{
					cfgFlag,
					&cli.StringFlag{Name: "camera", Usage: "camera name `NAME` from config (required)"},
					&cli.BoolFlag{Name: "capabilities", Value: true, Usage: "run read-only capability probe (default)"},
					&cli.IntFlag{Name: "sample-handle", Value: 0, Usage: "optional object handle for partial probes (`HANDLE`)"},
					&cli.DurationFlag{Name: "timeout", Value: 45 * time.Second, Usage: "maximum total probe time (`DURATION`)"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					handle := cmd.Int("sample-handle")
					if handle < 0 || uint64(handle) > math.MaxUint32 {
						return errors.New("--sample-handle must be between 0 and 4294967295")
					}
					return app.ProbeCapabilities(ctx, app.ProbeOptions{
						ConfigPath: cmd.String("config"), Camera: cmd.String("camera"),
						Capabilities: cmd.Bool("capabilities"), SampleHandle: uint32(handle),
						Timeout: cmd.Duration("timeout"),
					}, out, errOut)
				},
			},
			{
				Name:  "preview",
				Usage: "preview where files would be saved and what would download",
				Flags: []cli.Flag{
					cfgFlag,
					&cli.StringFlag{Name: "camera", Usage: "camera name `NAME` (default all cameras)"},
					&cli.StringFlag{Name: "preset", Usage: "layout preset override (`flat`, `year`, `month`, `date`, `folder`, `camera_year`, `custom`)"},
					&cli.StringFlag{Name: "dir-template", Usage: "dir_template override `TPL` for this preview"},
					&cli.StringFlag{Name: "filename-template", Usage: "filename_template override `TPL` for this preview"},
					&cli.BoolFlag{Name: "sample", Usage: "use built-in sample files offline without connecting to camera"},
					&cli.BoolFlag{Name: "live", Usage: "fetch fresh card listing read-only from camera"},
					&cli.IntFlag{Name: "limit", Value: 25, Usage: "max rows to display (`N`)"},
					&cli.BoolFlag{Name: "json", Usage: "print JSON instead of table"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return app.Preview(ctx, app.PreviewOptions{
						ConfigPath: cmd.String("config"),
						Camera:     cmd.String("camera"),
						Preset:     cmd.String("preset"),
						DirTmpl:    cmd.String("dir-template"),
						NameTmpl:   cmd.String("filename-template"),
						Sample:     cmd.Bool("sample"),
						Live:       cmd.Bool("live"),
						Limit:      cmd.Int("limit"),
						JSON:       cmd.Bool("json"),
					}, out)
				},
			},
			{
				Name:    "list",
				Aliases: []string{"ls"},
				Usage:   "list files on a camera and whether they are already imported",
				Flags: []cli.Flag{
					cfgFlag,
					&cli.StringFlag{Name: "camera", Usage: "camera name `NAME`"},
					&cli.BoolFlag{Name: "pending", Usage: "only show files not yet downloaded"},
					&cli.BoolFlag{Name: "cached", Usage: "read cached card listing from SQLite (works while daemon runs)"},
					&cli.BoolFlag{Name: "json", Usage: "print JSON output"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return app.List(ctx, app.ListOptions{
						ConfigPath: cmd.String("config"),
						Camera:     cmd.String("camera"),
						Pending:    cmd.Bool("pending"),
						Cached:     cmd.Bool("cached"),
						JSON:       cmd.Bool("json"),
						ErrOut:     errOut,
					}, out)
				},
			},
			{
				Name:  "check-config",
				Usage: "validate config.toml and layout templates offline",
				Flags: []cli.Flag{cfgFlag},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return app.CheckConfig(app.CheckConfigOptions{ConfigPath: cmd.String("config")}, out)
				},
			},
			{
				Name:   "healthcheck",
				Hidden: true,
				Usage:  "probe HTTP health endpoint (used by container healthcheck)",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "url", Value: "http://127.0.0.1:8787/healthz", Usage: "health URL"},
					&cli.DurationFlag{Name: "timeout", Value: 3 * time.Second, Usage: "request timeout"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return app.Healthcheck(ctx, cmd.String("url"), cmd.Duration("timeout"))
				},
			},
		},
	}

	if err := root.Run(ctx, args); err != nil {
		var ec interface{ ExitCode() int }
		if errors.As(err, &ec) && ec.ExitCode() == 0 {
			return 0
		}
		_, _ = fmt.Fprintln(errOut, "ptpdrop:", err)
		return 1
	}
	return 0
}
