package main

import (
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

func TestExecStreamsAndPreservesArgumentsAndExit(t *testing.T) {
	fake, record := provisionWeb(t)
	fake.execFn = func(id int, argv []string, in io.Reader, out, stderr io.Writer) error {
		if id != record.VMID || !reflect.DeepEqual(argv, []string{"tool", "-p", "--file", "two words", "$(id)", ""}) {
			t.Fatalf("wrong guest or arguments: %d %q", id, argv)
		}
		if _, err := io.Copy(out, in); err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(stderr, "guest error")
		return exec.Command("sh", "-c", "exit 23").Run()
	}
	cmd := execCommand()
	var out, stderr strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader("piped input"))
	cmd.SetArgs([]string{"web", "--", "tool", "-p", "--file", "two words", "$(id)", ""})
	cmd.SilenceUsage = true
	err := cmd.Execute()
	exit, ok := err.(*guestExit)
	if !ok || exit.ExitCode() != 23 || out.String() != "piped input" || stderr.String() != "guest error" {
		t.Fatalf("exit: %v; stdout %q stderr %q", err, out.String(), stderr.String())
	}
}

func TestExecRejectsUnavailableOrUnrelatedGuest(t *testing.T) {
	fake, record := provisionWeb(t)
	fake.execFn = func(int, []string, io.Reader, io.Writer, io.Writer) error {
		t.Fatal("ran command in an unverified guest")
		return nil
	}
	for _, status := range []proxmox.Status{proxmox.StatusStopped, proxmox.StatusPaused} {
		fake.status[record.VMID] = status
		if err := runExec(execCommand(), []string{"web", "id"}); err == nil || !strings.Contains(err.Error(), string(status)) {
			t.Fatalf("unexpected %s diagnostic: %v", status, err)
		}
	}
	fake.status[record.VMID] = proxmox.StatusRunning
	fake.names[record.VMID] = "other"
	if err := runExec(execCommand(), []string{"web", "id"}); err == nil || !strings.Contains(err.Error(), "unrelated") {
		t.Fatalf("unexpected identity diagnostic: %v", err)
	}
	if err := runExec(execCommand(), []string{"100", "id"}); err == nil || !strings.Contains(err.Error(), "no VMID mapping") {
		t.Fatalf("unexpected numeric fallback: %v", err)
	}
}
