package driver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
)

type Lima struct {
	Binary              string
	AgentBinary         string
	RuntimeImageArchive string
}

func NewLima() *Lima {
	return &Lima{Binary: env("LIMACTL", "limactl"), AgentBinary: os.Getenv("FORGE_HOST_AGENT_BINARY"), RuntimeImageArchive: os.Getenv("FORGE_RUNTIME_IMAGE_ARCHIVE")}
}

func (d *Lima) Ensure(ctx context.Context, request Request) (Host, error) {
	name := limaName(request.Name)
	providerID := "forge://" + name
	if output, err := exec.CommandContext(ctx, d.Binary, "list", name, "--json").Output(); err == nil {
		var instance struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(output, &instance); err != nil {
			return Host{}, fmt.Errorf("decode Lima instance state: %w", err)
		}
		if !strings.EqualFold(instance.Status, "Running") {
			if output, err := exec.CommandContext(ctx, d.Binary, "start", "--tty=false", name).CombinedOutput(); err != nil {
				return Host{}, fmt.Errorf("start existing Lima host: %w: %s", err, bytes.TrimSpace(output))
			}
		}
		return Host{ProviderID: providerID, Addresses: []infrav1.MachineAddress{{Type: "InternalDNS", Address: "lima-" + name + ".internal"}}}, nil
	}
	bootstrapData := bytes.ReplaceAll(request.BootstrapData, []byte("{{ forge_provider_id }}"), []byte(providerID))
	bootstrap, err := RenderCloudConfig(bootstrapData)
	if err != nil {
		return Host{}, err
	}
	relayPort, err := bootstrapAPIPort(bootstrapData)
	if err != nil {
		return Host{}, err
	}
	template, err := d.template(request, bootstrap, relayPort)
	if err != nil {
		return Host{}, err
	}
	tmp, err := os.CreateTemp("", "forge-lima-*.yaml")
	if err != nil {
		return Host{}, err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if _, err := tmp.Write(template); err != nil {
		tmp.Close()
		return Host{}, err
	}
	if err := tmp.Close(); err != nil {
		return Host{}, err
	}
	if output, err := exec.CommandContext(ctx, d.Binary, "create", "--tty=false", "--name", name, path).CombinedOutput(); err != nil {
		return Host{}, fmt.Errorf("create Lima host: %w: %s", err, bytes.TrimSpace(output))
	}
	if output, err := exec.CommandContext(ctx, d.Binary, "start", "--tty=false", name).CombinedOutput(); err != nil {
		return Host{}, fmt.Errorf("start Lima host: %w: %s", err, bytes.TrimSpace(output))
	}
	return Host{ProviderID: providerID, Addresses: []infrav1.MachineAddress{{Type: "InternalDNS", Address: "lima-" + name + ".internal"}}}, nil
}

func (d *Lima) Delete(ctx context.Context, requestName string) error {
	name := limaName(requestName)
	if err := exec.CommandContext(ctx, d.Binary, "list", name, "--json").Run(); err != nil {
		return nil
	}
	output, err := exec.CommandContext(ctx, d.Binary, "delete", "--force", name).CombinedOutput()
	if err != nil {
		return fmt.Errorf("delete Lima host: %w: %s", err, bytes.TrimSpace(output))
	}
	return nil
}

func (d *Lima) template(request Request, bootstrap string, relayPort int) ([]byte, error) {
	var provision strings.Builder
	provision.WriteString("#!/usr/bin/env bash\nset -euo pipefail\n")
	provision.WriteString("printf 'br_netfilter\\n' > /etc/modules-load.d/forge-kubernetes.conf\n")
	provision.WriteString("modprobe br_netfilter\n")
	provision.WriteString("printf 'net.bridge.bridge-nf-call-iptables = 1\\nnet.bridge.bridge-nf-call-ip6tables = 1\\nnet.ipv4.ip_forward = 1\\n' > /etc/sysctl.d/99-forge-kubernetes.conf\n")
	provision.WriteString("sysctl --system\n")
	provision.WriteString("FORGE_NO_PROXY='127.0.0.1,localhost,host.lima.internal,.svc,.cluster.local,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16'\n")
	provision.WriteString("export NO_PROXY=\"${NO_PROXY:+${NO_PROXY},}${FORGE_NO_PROXY}\"\n")
	provision.WriteString("export no_proxy=\"${no_proxy:+${no_proxy},}${FORGE_NO_PROXY}\"\n")
	provision.WriteString("FORGE_LIMA_HOST_IP=\"$(getent ahostsv4 host.lima.internal | awk 'NR == 1 { print $1 }')\"\n")
	provision.WriteString("iptables -t nat -C OUTPUT -p tcp -d \"${FORGE_LIMA_HOST_IP}\" --dport 6443 -j DNAT --to-destination \"${FORGE_LIMA_HOST_IP}:")
	provision.WriteString(strconv.Itoa(relayPort))
	provision.WriteString("\" 2>/dev/null || iptables -t nat -A OUTPUT -p tcp -d \"${FORGE_LIMA_HOST_IP}\" --dport 6443 -j DNAT --to-destination \"${FORGE_LIMA_HOST_IP}:")
	provision.WriteString(strconv.Itoa(relayPort))
	provision.WriteString("\"\n")
	provision.WriteString("install -d /etc/systemd/system/kubelet.service.d\n")
	provision.WriteString("printf '[Service]\\nEnvironment=\"NO_PROXY=%s\"\\nEnvironment=\"no_proxy=%s\"\\n' \"${FORGE_NO_PROXY}\" \"${FORGE_NO_PROXY}\" > /etc/systemd/system/kubelet.service.d/20-forge-no-proxy.conf\n")
	provision.WriteString("systemctl daemon-reload\n")
	if d.AgentBinary != "" {
		absolute, err := filepath.Abs(d.AgentBinary)
		if err != nil {
			return nil, err
		}
		provision.WriteString("install -m 0755 ")
		provision.WriteString(shellQuote(absolute))
		provision.WriteString(" /usr/local/bin/forge-host-agent\n")
		provision.WriteString("install -d /etc/forge\n")
		provision.WriteString("printf %s ")
		provision.WriteString(shellQuote(base64.StdEncoding.EncodeToString(request.AgentCA)))
		provision.WriteString(" | base64 --decode > /etc/forge/host-provider-ca.pem\n")
		provision.WriteString("cat > /etc/forge/host-agent.env <<'FORGE_AGENT_ENV'\nFORGE_AGENT_ENDPOINT=")
		provision.WriteString(request.AgentEndpoint)
		provision.WriteString("\nFORGE_AGENT_TOKEN=")
		provision.WriteString(request.AgentToken)
		provision.WriteString("\nFORGE_HOST_PROVISION=")
		provision.WriteString(request.ProvisionRef)
		provision.WriteString("\nFORGE_AGENT_CA=/etc/forge/host-provider-ca.pem\nFORGE_AGENT_ENV\n")
		provision.WriteString("cat > /etc/systemd/system/forge-host-agent.service <<'FORGE_AGENT_UNIT'\n[Unit]\nAfter=network-online.target\nWants=network-online.target\n[Service]\nEnvironmentFile=/etc/forge/host-agent.env\nExecStart=/usr/local/bin/forge-host-agent\nRestart=always\n[Install]\nWantedBy=multi-user.target\nFORGE_AGENT_UNIT\nsystemctl enable --now forge-host-agent\n")
	}
	if d.RuntimeImageArchive != "" {
		absolute, err := filepath.Abs(d.RuntimeImageArchive)
		if err != nil {
			return nil, err
		}
		provision.WriteString("ctr --namespace k8s.io images import ")
		provision.WriteString(shellQuote(absolute))
		provision.WriteByte('\n')
	}
	provision.WriteString(bootstrap)
	arch := request.Resources.Architecture
	if arch == "native" {
		arch = ""
	}
	yaml := fmt.Sprintf("base:\n- template:default\ncpus: %d\nmemory: %q\ndisk: %q\ncontainerd:\n  system: true\n  user: false\nnetworks:\n- lima: user-v2\n", request.Resources.CPUs, normalizeSize(request.Resources.Memory), normalizeSize(request.Resources.Disk))
	if arch != "" {
		yaml += "arch: " + arch + "\n"
	}
	yaml += "provision:\n- mode: system\n  script: |\n" + indent(provision.String(), "    ")
	return []byte(yaml), nil
}

var bootstrapAPIEndpointPattern = regexp.MustCompile(`(?m)^\s*apiServerEndpoint:\s*(?:\[[^]]+\]|[^:\s]+):([0-9]+)\s*$`)

func bootstrapAPIPort(data []byte) (int, error) {
	match := bootstrapAPIEndpointPattern.FindSubmatch(data)
	if len(match) != 2 {
		return 0, fmt.Errorf("bootstrap data has no kubeadm API server endpoint")
	}
	port, err := strconv.Atoi(string(match[1]))
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("bootstrap data has invalid kubeadm API server port %q", match[1])
	}
	return port, nil
}

func limaName(value string) string {
	value = regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(value), "-")
	value = strings.Trim(value, "-")
	if len(value) > 55 {
		value = value[:55]
	}
	return "forge-" + value
}
func indent(value, prefix string) string {
	return prefix + strings.ReplaceAll(strings.TrimSuffix(value, "\n"), "\n", "\n"+prefix) + "\n"
}
func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
