package operation

import (
	"encoding/base64"
	"fmt"
	"strings"

	"sigs.k8s.io/yaml"
)

type cloudConfig struct {
	WriteFiles []cloudFile `json:"write_files"`
	BootCmd    []any       `json:"bootcmd"`
	RunCmd     []any       `json:"runcmd"`
}

type cloudFile struct {
	Path        string `json:"path"`
	Content     string `json:"content"`
	Owner       string `json:"owner"`
	Permissions string `json:"permissions"`
	Encoding    string `json:"encoding"`
}

func RenderCloudConfig(data []byte) (string, error) {
	if !strings.Contains(string(data), "#cloud-config") {
		return "", fmt.Errorf("unsupported bootstrap format")
	}
	var cfg cloudConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return "", fmt.Errorf("decode bootstrap cloud-config: %w", err)
	}
	var out strings.Builder
	out.WriteString("#!/usr/bin/env bash\nset -euo pipefail\n")
	for _, file := range cfg.WriteFiles {
		if file.Path == "" || !strings.HasPrefix(file.Path, "/") {
			return "", fmt.Errorf("invalid bootstrap file path")
		}
		content := []byte(file.Content)
		if strings.Contains(strings.ToLower(file.Encoding), "b64") {
			decoded, err := base64.StdEncoding.DecodeString(file.Content)
			if err != nil {
				return "", fmt.Errorf("decode bootstrap file: %w", err)
			}
			content = decoded
		}
		out.WriteString("install -d ")
		out.WriteString(shellQuote(parent(file.Path)))
		out.WriteByte('\n')
		out.WriteString("printf %s ")
		out.WriteString(shellQuote(base64.StdEncoding.EncodeToString(content)))
		out.WriteString(" | base64 --decode > ")
		out.WriteString(shellQuote(file.Path))
		out.WriteByte('\n')
		if file.Owner != "" {
			out.WriteString("chown " + shellQuote(file.Owner) + " " + shellQuote(file.Path) + "\n")
		}
		if file.Permissions != "" {
			out.WriteString("chmod " + shellQuote(file.Permissions) + " " + shellQuote(file.Path) + "\n")
		}
	}
	for _, command := range append(cfg.BootCmd, cfg.RunCmd...) {
		line, err := commandLine(command)
		if err != nil {
			return "", err
		}
		out.WriteString(line + "\n")
	}
	return out.String(), nil
}

func commandLine(value any) (string, error) {
	switch command := value.(type) {
	case string:
		return command, nil
	case []any:
		parts := make([]string, len(command))
		for i, part := range command {
			parts[i] = shellQuote(fmt.Sprint(part))
		}
		return strings.Join(parts, " "), nil
	default:
		return "", fmt.Errorf("unsupported cloud-config command")
	}
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func parent(path string) string {
	if i := strings.LastIndex(path, "/"); i > 0 {
		return path[:i]
	}
	return "/"
}
