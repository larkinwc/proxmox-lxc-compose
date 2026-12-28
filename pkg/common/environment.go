package common

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/template"
	"gopkg.in/yaml.v3"
)

func readEnv(filename string, lookup func(string) (string, bool), required bool) (map[string]string, error) {
	file, err := os.Open(filename)
	if err != nil {
		if !required && os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot open environment file")
	}
	defer file.Close()
	values, err := dotenv.ParseWithLookup(file, lookup)
	if err != nil {
		// Both the path and dotenv parser errors can contain secrets.
		return nil, fmt.Errorf("invalid environment file")
	}
	return values, nil
}

func (s *service) environment(dir string, lookup template.Mapping) (map[string]string, error) {
	if s.Environment.IsZero() && s.EnvFile.IsZero() {
		return nil, nil
	}
	result := make(map[string]string)
	if !s.EnvFile.IsZero() {
		files := s.EnvFile.Content
		if s.EnvFile.Kind != yaml.SequenceNode {
			files = []*yaml.Node{&s.EnvFile}
		}
		for i, file := range files {
			entry := struct {
				Path     string `yaml:"path"`
				Required bool   `yaml:"required"`
			}{Required: true}
			switch file.Kind {
			case yaml.ScalarNode:
				if file.Tag == "!!str" {
					entry.Path = file.Value
				}
			case yaml.MappingNode:
				if err := decodeMapping(file, &entry); err != nil {
					return nil, fmt.Errorf("env_file[%d]: %w", i, err)
				}
			}
			if entry.Path == "" {
				return nil, fmt.Errorf("env_file[%d]: expected a path", i)
			}
			if !filepath.IsAbs(entry.Path) {
				entry.Path = filepath.Join(dir, entry.Path)
			}
			values, err := readEnv(entry.Path, func(key string) (string, bool) {
				if value, found := lookup(key); found {
					return value, true
				}
				value, found := result[key]
				return value, found
			}, entry.Required)
			if err != nil {
				return nil, fmt.Errorf("env_file[%d]: %w", i, err)
			}
			maps.Copy(result, values)
		}
	}
	inherit := func(key string) {
		if value, found := lookup(key); found {
			result[key] = value
		} else {
			delete(result, key)
		}
	}
	n := &s.Environment
	switch n.Kind {
	case 0:
	case yaml.MappingNode:
		var entries map[string]*string
		if err := n.Decode(&entries); err != nil {
			return nil, fmt.Errorf("line %d: invalid environment mapping or duplicate key", n.Line)
		}
		for key, value := range entries {
			if value == nil {
				inherit(key)
			} else {
				result[key] = *value
			}
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
				return nil, fmt.Errorf("line %d: expected environment KEY or KEY=value", item.Line)
			}
			key, value, set := strings.Cut(item.Value, "=")
			if set {
				result[key] = value
			} else {
				inherit(key)
			}
		}
	default:
		return nil, fmt.Errorf("line %d: environment must be a mapping or list", n.Line)
	}
	return result, nil
}

// Node.Decode alone would silently ignore unknown fields in long syntax.
func decodeMapping(n *yaml.Node, dst any) error {
	data, err := yaml.Marshal(n)
	if err != nil {
		return fmt.Errorf("line %d: invalid mapping", n.Line)
	}
	return decodeDocument(data, dst)
}
