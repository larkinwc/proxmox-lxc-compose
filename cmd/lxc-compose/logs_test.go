package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

func runLogs(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := logsCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := cmd.ExecuteContext(ctx)
	return out.String(), err
}

func TestLogsReadVerifiedGuestFile(t *testing.T) {
	fake, record := provisionWeb(t)
	const file = "/var/log/with spaces;$(id)"
	fake.execFn = func(id int, argv []string, _ io.Reader, out, _ io.Writer) error {
		if id != record.VMID || !slices.Equal(argv, []string{"tail", "-n", "0", "-f", file}) {
			return fmt.Errorf("unexpected exec in %d: %v", id, argv)
		}
		_, err := io.WriteString(out, "guest line\n")
		return err
	}
	if out, err := runLogs(t, "-f", "--tail", "0", "--log-file", file, "web"); err != nil || out != "guest line\n" {
		t.Fatalf("stream: %q, %v", out, err)
	}
	for _, args := range [][]string{{"-n", "-1"}, {"--since=-1h"}, {"--since=not-a-time"}, {"--log-file=relative"}, {"--log-file=/file", "-t"}, {"--log-file=/file", "--since=5m"}} {
		if _, err := runLogs(t, append(args, "web")...); err == nil || !strings.Contains(err.Error(), "--") {
			t.Errorf("invalid options %q: %v", args, err)
		}
	}
}

func TestLogsJournalAcrossProject(t *testing.T) {
	fake, db, web := lifecyclePair(t)
	fake.status[db], fake.status[web] = proxmox.StatusRunning, proxmox.StatusRunning
	fake.execFn = func(id int, argv []string, _ io.Reader, out, _ io.Writer) error {
		if argv[0] != "journalctl" || !slices.Contains(argv, "--since=@1704067200.000000") || !slices.Contains(argv, "--lines=2") || !slices.Contains(argv, "--output=short-iso-precise") {
			return fmt.Errorf("unexpected journal query: %v", argv)
		}
		_, err := fmt.Fprintf(out, "%d\nsecond\n", id)
		return err
	}
	out, err := runLogs(t, "--since", "2024-01-01T01:00:00+01:00", "-t", "-n2")
	if err != nil || !strings.Contains(out, fmt.Sprintf("db | %d\ndb | second\n", db)) || !strings.Contains(out, fmt.Sprintf("web | %d\nweb | second\n", web)) {
		t.Fatalf("logs from both guests: %q, %v", out, err)
	}
}

func TestLogsRejectWholeSelectionBeforeStreaming(t *testing.T) {
	fake, db, web := lifecyclePair(t)
	fake.status[db] = proxmox.StatusRunning
	fake.execFn = func(int, []string, io.Reader, io.Writer, io.Writer) error {
		t.Error("read guest logs for an unsafe selection")
		return nil
	}
	for _, state := range []proxmox.Status{proxmox.StatusPaused, proxmox.StatusStopped, proxmox.StatusUnknown} {
		fake.status[web] = state
		if _, err := runLogs(t, "db", "web"); err == nil || !strings.Contains(err.Error(), string(state)) {
			t.Fatalf("unexpected %s refusal: %v", state, err)
		}
	}
	fake.status[web], fake.names[web] = proxmox.StatusRunning, "unrelated"
	if _, err := runLogs(t, "web"); err == nil || !strings.Contains(err.Error(), "unrelated") {
		t.Fatalf("stale mapping: %v", err)
	}
	projectName = "different"
	if _, err := runLogs(t, "db"); err == nil || !strings.Contains(err.Error(), "no VMID mapping") {
		t.Fatalf("unmapped service: %v", err)
	}
}
