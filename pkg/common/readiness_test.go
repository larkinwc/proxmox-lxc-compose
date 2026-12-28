package common

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestComposeReadiness(t *testing.T) {
	cfg, err := Load(fixture(t, t.TempDir(), "compose.yaml", `services:
  ui: {depends_on: [worker, api]}
  worker: {depends_on: [db], healthcheck: {test: [CMD-SHELL, 'test -f /ready && true']}}
  api:
    depends_on: {db: {condition: service_healthy}, cache: {condition: service_started}}
    healthcheck: {test: 'test -n "$$HOME"'}
  db:
    healthcheck:
      test: [CMD, probe, 'two words', '']
      interval: 250ms
      timeout: 1s
      retries: 5
      start_period: 1m30s
  cache: {}
  unrelated: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.DependencyOrder([]string{"ui", "db"}); !slices.Equal(got, []string{"cache", "db", "api", "worker", "ui"}) {
		t.Fatalf("incorrect dependency expansion: %v", got)
	}
	if got := cfg.DependencyOrder([]string{"unrelated", "db", "cache"}); !slices.Equal(got, []string{"unrelated", "db", "cache"}) {
		t.Fatalf("reordered independent services: %v", got)
	}
	api, worker := cfg.Services["api"], cfg.Services["worker"]
	if api.DependsOn["db"] != "service_healthy" || api.DependsOn["cache"] != "service_started" || worker.DependsOn["db"] != "service_started" {
		t.Fatalf("incorrect conditions: %v %v", api.DependsOn, worker.DependsOn)
	}
	want := &Healthcheck{Test: []string{"probe", "two words", ""}, Interval: 250 * time.Millisecond, Timeout: time.Second, Retries: 5, StartPeriod: 90 * time.Second}
	if got := cfg.Services["db"].Healthcheck; !reflect.DeepEqual(got, want) {
		t.Fatalf("incorrect probe: %+v", got)
	}
	if !slices.Equal(api.Healthcheck.Test, []string{"sh", "-c", `test -n "$HOME"`}) || !slices.Equal(worker.Healthcheck.Test, []string{"sh", "-c", "test -f /ready && true"}) {
		t.Fatalf("incorrect shell probes: %+v %+v", api.Healthcheck, worker.Healthcheck)
	}
	if api.Healthcheck.Timeout <= 0 || api.Healthcheck.Interval <= 0 || api.Healthcheck.Retries <= 0 {
		t.Fatalf("unsafe probe defaults: %+v", api.Healthcheck)
	}
	before, err := json.Marshal(api)
	if err != nil {
		t.Fatal(err)
	}
	api.Healthcheck, api.DependsOn = nil, nil
	if after, err := json.Marshal(api); err != nil || string(before) != string(after) {
		t.Fatalf("readiness settings changed container identity: %s vs %s (%v)", before, after, err)
	}
}

func TestInvalidReadiness(t *testing.T) {
	dir := t.TempDir()
	for _, services := range []string{
		`a: {depends_on: [missing]}`,
		`a: {depends_on: [a]}`,
		`a: {depends_on: [b]}, b: {depends_on: [c]}, c: {depends_on: [a]}`,
		`a: {depends_on: [b, b]}, b: {}`,
		`a: {depends_on: {b: {condition: service_healthy}}}, b: {}`,
		`a: {depends_on: {b: {condition: service_completed_successfully}}}, b: {}`,
		`a: {depends_on: {b: {condition: service_started, required: false}}}, b: {}`,
		`a: {healthcheck: {}}`,
		`a: {healthcheck: {test: [CMD]}}`,
		`a: {healthcheck: {test: [CMD, ' ', sensitive]}}`,
		`a: {healthcheck: {test: [CMD, probe, null]}}`,
		`a: {healthcheck: {test: [CMD-SHELL, sensitive, extra]}}`,
		`a: {healthcheck: {test: [sensitive, probe]}}`,
		`a: {healthcheck: {test: sensitive, interval: 0s}}`,
		`a: {healthcheck: {test: probe, timeout: sensitive}}`,
		`a: {healthcheck: {test: probe, start_period: -1s}}`,
		`a: {healthcheck: {test: probe, interval: 999999999999h}}`,
		`a: {healthcheck: {test: probe, retries: 0}}`,
		`a: {healthcheck: {test: probe, retries: 1.5}}`,
	} {
		_, err := Load(fixture(t, dir, "compose.yml", "services: {"+services+"}"))
		if err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Errorf("%s: expected sanitized rejection, got %v", services, err)
		}
	}
}
