package operation

import (
	"fmt"
	"reflect"
	"testing"
)

func TestContainerdInstallCommandsSupportCommonLinuxPackageManagers(t *testing.T) {
	tests := []struct {
		manager string
		want    []commandSpec
	}{
		{manager: "apt-get", want: []commandSpec{{Name: "apt-get", Args: []string{"update"}}, {Name: "apt-get", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "dnf", want: []commandSpec{{Name: "dnf", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "yum", want: []commandSpec{{Name: "yum", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "zypper", want: []commandSpec{{Name: "zypper", Args: []string{"--non-interactive", "install", "containerd"}}}},
		{manager: "pacman", want: []commandSpec{{Name: "pacman", Args: []string{"-Sy", "--noconfirm", "containerd"}}}},
		{manager: "apk", want: []commandSpec{{Name: "apk", Args: []string{"add", "containerd"}}}},
	}
	for _, test := range tests {
		t.Run(test.manager, func(t *testing.T) {
			commands, err := containerdInstallCommands(func(name string) (string, error) {
				if name == test.manager {
					return "/usr/bin/" + name, nil
				}
				return "", fmt.Errorf("not found")
			})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(commands, test.want) {
				t.Fatalf("commands = %#v, want %#v", commands, test.want)
			}
		})
	}
}

func TestContainerdInstallCommandsRejectUnsupportedLinux(t *testing.T) {
	_, err := containerdInstallCommands(func(string) (string, error) { return "", fmt.Errorf("not found") })
	if err == nil {
		t.Fatal("expected an error when no supported package manager is available")
	}
}
