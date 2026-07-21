package operation

import (
	"strings"
	"testing"
)

func TestRenderCloudConfigPreservesTypedCommandsAndFiles(t *testing.T) {
	raw := []byte("#cloud-config\nwrite_files:\n- path: /etc/forge/test\n  content: hello\n  permissions: '0600'\nruncmd:\n- [kubeadm, join, example:6443]\n")
	script, err := RenderCloudConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"/etc/forge/test", "chmod '0600'", "'kubeadm' 'join' 'example:6443'"} {
		if !strings.Contains(script, expected) {
			t.Fatalf("script does not contain %q:\n%s", expected, script)
		}
	}
}
