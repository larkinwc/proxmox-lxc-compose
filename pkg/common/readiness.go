package common

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Healthcheck contains the guest argv and timing policy for readiness probes.
type Healthcheck struct {
	Test        []string
	Interval    time.Duration
	Timeout     time.Duration
	StartPeriod time.Duration
	Retries     int
}

type healthOptions struct {
	Test        yaml.Node `yaml:"test"`
	Interval    *string   `yaml:"interval"`
	Timeout     *string   `yaml:"timeout"`
	StartPeriod *string   `yaml:"start_period"`
	Retries     *string   `yaml:"retries"`
}

func (o *healthOptions) parse() (*Healthcheck, error) {
	h := &Healthcheck{Interval: 30 * time.Second, Timeout: 30 * time.Second, Retries: 3}
	for _, field := range []struct {
		name string
		raw  *string
		dst  *time.Duration
	}{
		{"interval", o.Interval, &h.Interval},
		{"timeout", o.Timeout, &h.Timeout},
		{"start_period", o.StartPeriod, &h.StartPeriod},
	} {
		if field.raw == nil {
			continue
		}
		d, err := time.ParseDuration(*field.raw)
		if err != nil || d < 0 || (d == 0 && field.name != "start_period") {
			return nil, fmt.Errorf("invalid %s duration", field.name)
		}
		*field.dst = d
	}
	if o.Retries != nil {
		n, err := strconv.Atoi(*o.Retries)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("retries must be a positive integer")
		}
		h.Retries = n
	}
	test := &o.Test
	switch {
	case test.Kind == yaml.ScalarNode && test.Tag == "!!str":
		h.Test = []string{"sh", "-c", test.Value}
	case test.Kind == yaml.SequenceNode && len(test.Content) >= 2:
		args := test.Content[1:]
		for _, arg := range args {
			if arg.Kind != yaml.ScalarNode || arg.Tag != "!!str" {
				return nil, fmt.Errorf("test arguments must be strings")
			}
		}
		switch test.Content[0].Value {
		case "CMD":
			h.Test = make([]string, len(args))
			for i, arg := range args {
				h.Test[i] = arg.Value
			}
		case "CMD-SHELL":
			if len(args) != 1 {
				return nil, fmt.Errorf("CMD-SHELL requires one command string")
			}
			h.Test = []string{"sh", "-c", args[0].Value}
		default:
			return nil, fmt.Errorf("test must start with CMD or CMD-SHELL")
		}
		test = args[0]
	default:
		return nil, fmt.Errorf("test requires a command string or CMD/CMD-SHELL list")
	}
	if strings.TrimSpace(test.Value) == "" {
		return nil, fmt.Errorf("empty test command")
	}
	for _, arg := range h.Test {
		if strings.ContainsRune(arg, 0) {
			return nil, fmt.Errorf("invalid test argument")
		}
	}
	return h, nil
}

func dependencies(node *yaml.Node) (map[string]string, error) {
	if node.IsZero() {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode && node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("depends_on must be a list or mapping")
	}
	deps := make(map[string]string)
	for i := 0; i < len(node.Content); i++ {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || strings.TrimSpace(key.Value) == "" {
			return nil, fmt.Errorf("invalid depends_on service name")
		}
		if _, exists := deps[key.Value]; exists {
			return nil, fmt.Errorf("duplicate depends_on service %q", key.Value)
		}
		condition := "service_started"
		if node.Kind == yaml.MappingNode {
			i++
			options := node.Content[i]
			if options.Kind != yaml.MappingNode || len(options.Content) != 2 || options.Content[0].Value != "condition" {
				return nil, fmt.Errorf("depends_on %q requires only a condition", key.Value)
			}
			condition = options.Content[1].Value
			if condition != "service_started" && condition != "service_healthy" {
				return nil, fmt.Errorf("unsupported depends_on condition for %q", key.Value)
			}
		}
		deps[key.Value] = condition
	}
	return deps, nil
}

func (c *ComposeConfig) validateDependencies() error {
	seen := make(map[string]bool)
	var visit func(string) error
	visit = func(name string) error {
		if done, ok := seen[name]; ok {
			if !done {
				return fmt.Errorf("depends_on cycle involving service %q", name)
			}
			return nil
		}
		seen[name] = false
		for dep, condition := range c.Services[name].DependsOn {
			target, ok := c.Services[dep]
			if !ok {
				return fmt.Errorf("service %q depends on undefined service %q", name, dep)
			}
			if condition == "service_healthy" && target.Healthcheck == nil {
				return fmt.Errorf("service %q requires a healthcheck on %q", name, dep)
			}
			if err := visit(dep); err != nil {
				return err
			}
		}
		seen[name] = true
		return nil
	}
	for name, service := range c.Services {
		if len(service.DependsOn) == 0 {
			continue
		}
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}

// DependencyOrder expands selected services, visiting each prerequisite once
// before its dependents. Load has already validated the graph.
func (c *ComposeConfig) DependencyOrder(names []string) []string {
	seen := make(map[string]bool, len(names))
	order := make([]string, 0, len(names))
	var visit func(string)
	visit = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		for _, dep := range slices.Sorted(maps.Keys(c.Services[name].DependsOn)) {
			visit(dep)
		}
		order = append(order, name)
	}
	for _, name := range names {
		visit(name)
	}
	return order
}
