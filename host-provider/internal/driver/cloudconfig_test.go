package driver

import (
	"strings"
	"testing"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
)

func TestRenderCloudConfigAcceptsCAPITemplateHeader(t *testing.T) {
	bootstrap := []byte(`## template: jinja
#cloud-config
write_files:
- path: /run/kubeadm/join.yaml
  permissions: "0640"
  content: join
runcmd:
- kubeadm join --config /run/kubeadm/join.yaml
`)
	rendered, err := RenderCloudConfig(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "kubeadm join --config /run/kubeadm/join.yaml") {
		t.Fatalf("rendered script does not contain kubeadm join: %s", rendered)
	}
}

func TestRenderCloudConfigRejectsUnknownPreamble(t *testing.T) {
	_, err := RenderCloudConfig([]byte("# unknown\n#cloud-config\nruncmd: []\n"))
	if err == nil {
		t.Fatal("expected an unsupported bootstrap format error")
	}
}

func TestLimaTemplateConfiguresKubernetesNetworking(t *testing.T) {
	template, err := (&Lima{}).template(Request{Resources: infrav1.MachineResources{CPUs: 2, Memory: "4Gi", Disk: "20Gi", Architecture: "native"}}, "kubeadm join\n", 16473)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"modprobe br_netfilter", "net.bridge.bridge-nf-call-iptables = 1", "net.ipv4.ip_forward = 1", "sysctl --system", "FORGE_NO_PROXY=", "kubelet.service.d/20-forge-no-proxy.conf", "--dport 6443", "${FORGE_LIMA_HOST_IP}:16473"} {
		if !strings.Contains(string(template), expected) {
			t.Fatalf("Lima template does not contain %q: %s", expected, template)
		}
	}
}

func TestBootstrapAPIPort(t *testing.T) {
	port, err := bootstrapAPIPort([]byte("content: |\n  discovery:\n    bootstrapToken:\n      apiServerEndpoint: 192.168.104.2:16473\n"))
	if err != nil {
		t.Fatal(err)
	}
	if port != 16473 {
		t.Fatalf("bootstrap API port = %d, want 16473", port)
	}
}
