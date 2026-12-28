package common

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/template"
	"github.com/mattn/go-shellwords"
	"gopkg.in/yaml.v3"
)

type composeFile struct {
	Version  string                      `yaml:"version"`
	Services map[string]service          `yaml:"services"`
	Volumes  map[string]volumeDefinition `yaml:"volumes"`
}

type proxmoxOptions struct {
	Network  *NetworkConfig  `yaml:"network"`
	Storage  *StorageConfig  `yaml:"storage"`
	Security *SecurityConfig `yaml:"security"`
	CPU      *CPUConfig      `yaml:"cpu"`
	Memory   *MemoryConfig   `yaml:"memory"`
}

type service struct {
	Legacy      proxmoxOptions    `yaml:",inline"`
	Proxmox     proxmoxOptions    `yaml:"x-proxmox"`
	Image       string            `yaml:"image"`
	Ports       []PortForward     `yaml:"ports"`
	Devices     []DeviceConfig    `yaml:"devices"`
	Command     arguments         `yaml:"command"`
	Entrypoint  arguments         `yaml:"entrypoint"`
	Env         map[string]string `yaml:"env"`
	Environment yaml.Node         `yaml:"environment"`
	EnvFile     yaml.Node         `yaml:"env_file"`
	Volumes     []volumeMount     `yaml:"volumes"`
	CPUs        *string           `yaml:"cpus"`
	MemLimit    *string           `yaml:"mem_limit"`
	DependsOn   yaml.Node         `yaml:"depends_on"`
	Healthcheck *healthOptions    `yaml:"healthcheck"`
}

// Load reads one document, preserving literal dollars in legacy lxc-compose files.
func Load(filename string) (*ComposeConfig, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to read config: %w", err)
	}
	dir := filepath.Dir(filename)
	lookup := os.LookupEnv
	switch filepath.Base(filename) {
	case "lxc-compose.yaml", "lxc-compose.yml":
	default:
		defaults, err := readEnv(filepath.Join(dir, ".env"), lookup, false)
		if err != nil {
			return nil, fmt.Errorf(".env: %w", err)
		}
		lookup = func(key string) (string, bool) {
			if value, found := os.LookupEnv(key); found {
				return value, true
			}
			value, found := defaults[key]
			return value, found
		}
		if bytes.ContainsRune(data, '$') {
			var node yaml.Node
			if err := decodeDocument(data, &node); err != nil {
				return nil, fmt.Errorf("failed to parse %s: %w", filename, err)
			}
			if err := interpolate(&node, lookup); err != nil {
				return nil, err
			}
			// Expand scalar values, never YAML syntax. Decode the resulting
			// document with KnownFields, which Node.Decode does not support.
			if !node.IsZero() {
				data, err = yaml.Marshal(&node)
				if err != nil {
					return nil, fmt.Errorf("cannot encode interpolated document")
				}
			}
		}
	}
	var doc composeFile
	if err := decodeDocument(data, &doc); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", filename, err)
	}
	if len(doc.Services) == 0 {
		return nil, fmt.Errorf("no services defined in config %s", filename)
	}
	volumes, err := resolveVolumes(doc.Volumes)
	if err != nil {
		return nil, err
	}
	config := &ComposeConfig{Services: make(map[string]Container, len(doc.Services))}
	owners := make(map[string]string)
	for name, input := range doc.Services {
		c, err := input.container(dir, lookup)
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		if err := attachVolumes(&c, name, input.Volumes, volumes, owners); err != nil {
			return nil, fmt.Errorf("service %q volumes: %w", name, err)
		}
		config.Services[name] = c
	}
	if err := config.validateDependencies(); err != nil {
		return nil, err
	}
	return config, nil
}

func decodeDocument(data []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil && err != io.EOF {
		// yaml.TypeError can quote command arguments or environment values.
		if typed, ok := err.(*yaml.TypeError); ok {
			for i, message := range typed.Errors {
				if line, _, found := strings.Cut(message, ": cannot unmarshal "); found {
					typed.Errors[i] = line + ": incorrect YAML value type"
				}
			}
		}
		return err
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return fmt.Errorf("expected a single YAML document")
	}
	return nil
}

func interpolate(node *yaml.Node, lookup template.Mapping) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" && strings.Contains(node.Value, "$") {
		value, err := template.SubstituteWithOptions(node.Value, lookup, template.WithoutLogging)
		if err != nil {
			return fmt.Errorf("line %d: invalid interpolation or missing required variable", node.Line)
		}
		node.Value = value
		// Allow typed x-proxmox fields and long-form booleans to use
		// interpolation too. Preserve the scalar text for string fields.
		switch value {
		case "true", "false":
			node.Tag, node.Style = "!!bool", 0
		default:
			if n, err := strconv.ParseInt(value, 10, 64); err == nil && strconv.FormatInt(n, 10) == value {
				node.Tag, node.Style = "!!int", 0
			}
		}
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			continue
		}
		if err := interpolate(child, lookup); err != nil {
			return err
		}
	}
	return nil
}

type arguments []string

func (args *arguments) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		return n.Decode((*[]string)(args))
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return fmt.Errorf("line %d: expected command string or argument list", n.Line)
	}
	// Never evaluate substitutions or execute a shell on the host.
	parser := shellwords.Parser{}
	words, err := parser.Parse(n.Value)
	if err != nil || parser.Position >= 0 {
		return fmt.Errorf("line %d: invalid command; use an argument list", n.Line)
	}
	*args = words
	return nil
}

func (s *service) container(dir string, lookup template.Mapping) (Container, error) {
	p, l := s.Proxmox, s.Legacy
	if p.Network != nil && l.Network != nil || p.Storage != nil && l.Storage != nil ||
		p.Security != nil && l.Security != nil || p.CPU != nil && l.CPU != nil ||
		p.Memory != nil && l.Memory != nil {
		return Container{}, fmt.Errorf("duplicate settings in service and x-proxmox")
	}
	c := Container{
		Image: s.Image, Ports: s.Ports, Devices: s.Devices,
		Command: s.Command, Entrypoint: s.Entrypoint, Env: s.Env,
		Network:  cmp.Or(p.Network, l.Network),
		Storage:  cmp.Or(p.Storage, l.Storage),
		Security: cmp.Or(p.Security, l.Security),
		CPU:      cmp.Or(p.CPU, l.CPU),
		Memory:   cmp.Or(p.Memory, l.Memory),
	}
	if s.CPUs != nil {
		if c.CPU == nil {
			c.CPU = &CPUConfig{}
		}
		if c.CPU.Cores != nil || c.CPU.Quota != nil || c.CPU.Period != nil {
			return c, fmt.Errorf("cpus conflicts with cpu.cores or quota/period")
		}
		value, err := strconv.ParseFloat(*s.CPUs, 64)
		cores := int(value)
		if err != nil || cores < 1 || float64(cores) != value {
			return c, fmt.Errorf("cpus must be a positive whole number")
		}
		c.CPU.Cores = &cores
	}
	if s.MemLimit != nil {
		if c.Memory == nil {
			c.Memory = &MemoryConfig{}
		}
		if c.Memory.Limit != "" {
			return c, fmt.Errorf("mem_limit conflicts with memory.limit")
		}
		mb, err := sizeInUnits(*s.MemLimit, 2)
		if err != nil {
			return c, fmt.Errorf("invalid mem_limit")
		}
		c.Memory.Limit = strconv.Itoa(mb) + "M"
	}
	var err error
	if c.DependsOn, err = dependencies(&s.DependsOn); err != nil {
		return c, err
	}
	if s.Healthcheck != nil {
		if c.Healthcheck, err = s.Healthcheck.parse(); err != nil {
			return c, fmt.Errorf("healthcheck: %w", err)
		}
	}
	c.Environment, err = s.environment(dir, lookup)
	return c, err
}

var composeSize = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)([kmgt]?)b?$`)

// Compose sizes without a unit are bytes. Round up to Proxmox allocation units.
func sizeInUnits(raw string, power int) (int, error) {
	parts := composeSize.FindStringSubmatch(raw)
	if parts == nil {
		return 0, fmt.Errorf("invalid size")
	}
	n, err := strconv.ParseFloat(parts[1], 64)
	unit := strings.Index(" KMGT", strings.ToUpper(parts[2]))
	result := int(math.Ceil(math.Ldexp(n, 10*(unit-power))))
	if err != nil || result <= 0 {
		return 0, fmt.Errorf("size must be positive and in range")
	}
	return result, nil
}
