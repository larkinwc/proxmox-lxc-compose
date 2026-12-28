package main

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

func TestUpWaitBlocksDependentUntilHealthy(t *testing.T) {
	fake, cleanup := setupBackendTest(t)
	defer cleanup()
	configFile = writeComposeFile(t, `services:
  api:
    image: local:vztmpl/base.tar.xz
    depends_on: {db: {condition: service_healthy}}
    healthcheck: {test: [CMD, api-ready], retries: 1}
  db:
    image: local:vztmpl/base.tar.xz
    healthcheck: {test: [CMD, db-ready], retries: 1}
`)
	cmd := upCmdForTest()
	cmd.Flags().Bool("wait", true, "")
	fail := "db"
	fake.execFn = func(id int, argv []string, _ io.Reader, _, _ io.Writer) error {
		name := fake.names[id]
		if argv[0] != name+"-ready" {
			t.Fatalf("wrong probe: %v for %s", argv, name)
		}
		if name == fail {
			return fmt.Errorf("sensitive output")
		}
		return nil
	}
	for _, name := range []string{"db", "api"} {
		fail = name
		err := upCmdRunE(cmd, []string{"api"})
		if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("failure %s: %v", name, err)
		}
		if name == "db" && (len(fake.created) != 1 || fake.names[100] != "db") {
			t.Fatalf("started dependent early: %v", fake.names)
		}
	}
	fail = ""
	if err := upCmdRunE(cmd, []string{"api"}); err != nil {
		t.Fatal(err)
	}
	if fake.status[100] != proxmox.StatusRunning || fake.status[101] != proxmox.StatusRunning {
		t.Fatal(fake.status)
	}
}
