package main

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/common"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

func TestWaitReadyStartPeriod(t *testing.T) {
	backend := newFakeBackend()
	backend.status[101] = proxmox.StatusRunning
	argv := []string{"sh", "-c", "test -f /ready"}
	check := &common.Healthcheck{Test: argv, Timeout: time.Second, Interval: time.Millisecond, StartPeriod: time.Hour, Retries: 1}
	calls := 0
	backend.execFn = func(id int, args []string, in io.Reader, out, stderr io.Writer) error {
		if id != 101 || !slices.Equal(args, argv) || in != nil || out != io.Discard || stderr != io.Discard {
			t.Fatalf("unexpected healthcheck invocation: %d %q, streams %T/%T/%T", id, args, in, out, stderr)
		}
		calls++
		if calls == 1 {
			return errors.New("not ready")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitReady(ctx, backend, "db", 101, check); err != nil || calls != 2 {
		t.Fatalf("expected success during grace period, calls=%d err=%v", calls, err)
	}
}

func TestWaitReadyFailureRedaction(t *testing.T) {
	backend := newFakeBackend()
	backend.status[101] = proxmox.StatusRunning
	check := &common.Healthcheck{Test: []string{"probe", "secret"}, Timeout: time.Second, Interval: time.Millisecond, Retries: 2}
	calls := 0
	backend.execFn = func(int, []string, io.Reader, io.Writer, io.Writer) error {
		calls++
		return errors.New("failed to execute probe secret")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := waitReady(ctx, backend, "db", 101, check)
	if calls != 2 || err == nil || !strings.Contains(err.Error(), "db") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected sanitized failure after two attempts, calls=%d err=%v", calls, err)
	}
}

type timedProbeBackend struct {
	*fakeBackend
	calls int
}

func (b *timedProbeBackend) Exec(ctx context.Context, _ int, _ []string, _ io.Reader, _, _ io.Writer) error {
	b.calls++
	if b.calls == 1 {
		<-ctx.Done()
	}
	return ctx.Err()
}

func TestWaitReadyProbeTimeoutAllowsRetry(t *testing.T) {
	backend := &timedProbeBackend{fakeBackend: newFakeBackend()}
	backend.status[101] = proxmox.StatusRunning
	check := &common.Healthcheck{Test: []string{"probe"}, Timeout: time.Millisecond, Interval: time.Millisecond, Retries: 2}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitReady(ctx, backend, "db", 101, check); err != nil || backend.calls != 2 {
		t.Fatalf("expected a fresh timeout on retry, calls=%d err=%v", backend.calls, err)
	}
}

func TestWaitReadyRequiresRunning(t *testing.T) {
	backend := newFakeBackend()
	backend.status[101] = proxmox.StatusPaused
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := waitReady(ctx, backend, "db", 101, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("paused container should wait for cancellation, got %v", err)
	}
	backend.status[101] = proxmox.StatusRunning
	if err := waitReady(context.Background(), backend, "db", 101, nil); err != nil {
		t.Fatal(err)
	}
}
