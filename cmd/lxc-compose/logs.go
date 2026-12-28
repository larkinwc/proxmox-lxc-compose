package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/spf13/cobra"
)

func init() {
	addComposeCommand(logsCommand())
}

type logOptions struct {
	follow, timestamps bool
	tail, since, file  string
}

func logsCommand() *cobra.Command {
	var opts logOptions
	cmd := &cobra.Command{
		Use:   "logs [SERVICE...]",
		Short: "Read running services' journals or a log file inside the guests",
		Long: `Show the guest systemd journal, or use --log-file with a guest path for
images without journald. Proxmox does not capture Docker stdout/stderr.
With no names, select all services in the Compose file. All must be running.
Use -f before logs to select a Compose file, or after logs to follow output.`,
		Example: `  lxc-compose logs -f --tail 50 web
  lxc-compose -f stack.yml logs --since 30m -t db
  lxc-compose logs -f --log-file /var/log/nginx/access.log web`,
		RunE: func(cmd *cobra.Command, args []string) error {
			argv, err := opts.command()
			if err != nil {
				return err
			}
			return streamLogs(cmd, args, argv)
		},
	}
	cmd.Flags().BoolVarP(&opts.follow, "follow", "f", false, "Follow new log entries")
	cmd.Flags().StringVarP(&opts.tail, "tail", "n", "all", "Number of recent entries per service, or all")
	cmd.Flags().BoolVarP(&opts.timestamps, "timestamps", "t", false, "Include journal timestamps")
	cmd.Flags().StringVar(&opts.since, "since", "", "Journal entries since an RFC3339 time or duration (e.g. 30m)")
	cmd.Flags().StringVar(&opts.file, "log-file", "", "Read this absolute guest path with tail instead of journalctl")
	return cmd
}

func (o logOptions) command() ([]string, error) {
	if o.tail != "all" {
		if _, err := strconv.ParseUint(o.tail, 10, 63); err != nil {
			return nil, fmt.Errorf("--tail must be all or a non-negative line count")
		}
	}
	if o.file != "" {
		if !path.IsAbs(o.file) {
			return nil, fmt.Errorf("--log-file requires an absolute path inside the guest")
		}
		if o.since != "" || o.timestamps {
			return nil, fmt.Errorf("--since and --timestamps require the guest journal, not --log-file")
		}
		count := o.tail
		if count == "all" {
			count = "+1"
		}
		argv := []string{"tail", "-n", count}
		if o.follow {
			argv = append(argv, "-f")
		}
		return append(argv, o.file), nil
	}
	format := "cat"
	if o.timestamps {
		format = "short-iso-precise"
	}
	argv := []string{"journalctl", "--no-pager", "--quiet", "--output=" + format}
	if o.tail != "all" {
		argv = append(argv, "--lines="+o.tail)
	} else if o.follow {
		argv = append(argv, "--no-tail")
	}
	if o.follow {
		argv = append(argv, "--follow")
	}
	if o.since != "" {
		start, err := time.Parse(time.RFC3339, o.since)
		if err != nil {
			d, err := time.ParseDuration(o.since)
			if err != nil || d < 0 {
				return nil, fmt.Errorf("--since requires an RFC3339 timestamp or a non-negative duration such as 30m")
			}
			start = time.Now().Add(-d)
		}
		argv = append(argv, fmt.Sprintf("--since=@%d.%06d", start.Unix(), start.Nanosecond()/1000))
	}
	return argv, nil
}

func streamLogs(cmd *cobra.Command, names, argv []string) error {
	if len(names) == 0 {
		compose, err := loadProjectCompose()
		if err != nil {
			return err
		}
		names, err = selectedServices(compose, nil)
		if err != nil {
			return err
		}
	} else {
		slices.Sort(names)
		names = slices.Compact(names)
	}
	backend, err := newBackend()
	if err != nil {
		return err
	}
	targets, err := resolveTargets(backend, names)
	if err != nil {
		return err
	}
	for i, target := range targets {
		if target.Status != proxmox.StatusRunning {
			return fmt.Errorf("service %q is %s; logs requires a running container", names[i], target.Status)
		}
	}

	ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	out, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
	var mu sync.Mutex
	results := make(chan error, len(targets))
	for i, target := range targets {
		name := names[i]
		go func() {
			stdout, diagnostics := out, stderr
			if len(targets) > 1 {
				stdout = &logWriter{mu: &mu, dst: out, prefix: name + " | "}
				diagnostics = &logWriter{mu: &mu, dst: stderr, prefix: name + " | "}
			}
			err := backend.Exec(ctx, target.VMID, argv, nil, stdout, diagnostics)
			if err != nil {
				err = fmt.Errorf("logs for %q (VMID %d): %w", name, target.VMID, err)
				if argv[0] == "journalctl" {
					err = fmt.Errorf("%w; for guests without journald use --log-file /path/in/guest", err)
				}
			}
			results <- err
		}()
	}
	var first error
	for range targets {
		if err := <-results; err != nil && ctx.Err() == nil {
			first = err
			cancel()
		}
	}
	return first
}

// Prefix each line without buffering arbitrarily long guest output.
type logWriter struct {
	mu      *sync.Mutex
	dst     io.Writer
	prefix  string
	partial bool
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written := 0
	for len(p) > 0 {
		if !w.partial {
			if _, err := io.WriteString(w.dst, w.prefix); err != nil {
				return written, err
			}
		}
		end := bytes.IndexByte(p, '\n') + 1
		w.partial = end == 0
		if w.partial {
			end = len(p)
		}
		n, err := w.dst.Write(p[:end])
		written += n
		if err != nil {
			return written, err
		}
		p = p[end:]
	}
	return written, nil
}
