package inventory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
)

func Collect(ctx context.Context) agentv1.Inventory {
	return agentv1.Inventory{
		CPU: cpuInventory(), Memory: memoryInventory(), Disks: diskInventory(ctx),
		OS: osInventory(ctx), Addresses: addresses(), NVIDIAGPU: nvidiaInventory(ctx),
		MachineID: machineID("/etc/machine-id"), Runtime: runtimeInventory("/opt/forge/runtime/current/manifest.json", "/sys/fs/cgroup/cgroup.controllers"),
	}
}

func machineID(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func runtimeInventory(manifestPath, cgroupControllersPath string) forgev1alpha1.NodeRuntimeInventory {
	inventory := forgev1alpha1.NodeRuntimeInventory{CgroupMode: "v1"}
	if _, err := os.Stat(cgroupControllersPath); err == nil {
		inventory.CgroupMode = "v2"
	}
	raw, err := os.ReadFile(manifestPath)
	if err == nil {
		_ = json.Unmarshal(raw, &inventory)
		if _, err := os.Stat(cgroupControllersPath); err == nil {
			inventory.CgroupMode = "v2"
		} else {
			inventory.CgroupMode = "v1"
		}
	}
	return inventory
}

func cpuInventory() forgev1alpha1.NodeCPUInventory {
	inventory := forgev1alpha1.NodeCPUInventory{Architecture: runtime.GOARCH, Cores: int32(runtime.NumCPU())}
	file, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return inventory
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), ":")
		if ok && (strings.TrimSpace(key) == "model name" || strings.TrimSpace(key) == "Model") {
			inventory.Model = strings.TrimSpace(value)
			break
		}
	}
	return inventory
}

func memoryInventory() string {
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return ""
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			return fields[1] + "Ki"
		}
	}
	return ""
}

func diskInventory(ctx context.Context) []forgev1alpha1.NodeDiskInventory {
	output, err := exec.CommandContext(ctx, "lsblk", "-b", "-d", "-n", "-o", "NAME,SIZE,ROTA,TYPE").Output()
	if err != nil {
		return nil
	}
	var disks []forgev1alpha1.NodeDiskInventory
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[3] != "disk" {
			continue
		}
		rotational := fields[2] == "1"
		disks = append(disks, forgev1alpha1.NodeDiskInventory{Name: fields[0], Capacity: fields[1], Rotational: rotational})
	}
	return disks
}

func osInventory(ctx context.Context) forgev1alpha1.NodeOSInventory {
	inventory := forgev1alpha1.NodeOSInventory{}
	if raw, err := os.ReadFile("/etc/os-release"); err == nil {
		values := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok {
				values[key] = strings.Trim(strings.TrimSpace(value), `"`)
			}
		}
		inventory.Name = values["NAME"]
		inventory.Version = values["VERSION_ID"]
	}
	if output, err := exec.CommandContext(ctx, "uname", "-r").Output(); err == nil {
		inventory.Kernel = strings.TrimSpace(string(output))
	}
	return inventory
}

func addresses() []forgev1alpha1.NodeAddress {
	interfaces, _ := net.Interfaces()
	var result []forgev1alpha1.NodeAddress
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		values, _ := iface.Addrs()
		for _, value := range values {
			host, _, err := net.ParseCIDR(value.String())
			if err == nil && host.IsGlobalUnicast() {
				result = append(result, forgev1alpha1.NodeAddress{Type: "InternalIP", Address: host.String()})
			}
		}
	}
	return result
}

func nvidiaInventory(ctx context.Context) forgev1alpha1.NVIDIAInventory {
	output, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=name,uuid", "--format=csv,noheader").Output()
	if err != nil {
		return forgev1alpha1.NVIDIAInventory{}
	}
	result := forgev1alpha1.NVIDIAInventory{}
	for _, line := range bytes.Split(bytes.TrimSpace(output), []byte("\n")) {
		parts := strings.SplitN(string(line), ",", 2)
		if len(parts) != 2 {
			continue
		}
		model, uuid := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if result.Model == "" {
			result.Model = model
		}
		result.UUIDs = append(result.UUIDs, uuid)
	}
	result.Count = int32(len(result.UUIDs))
	return result
}

// ParseByteSize is exposed for tests of lsblk fixture values.
func ParseByteSize(value string) (int64, error) {
	size, err := strconv.ParseInt(value, 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("invalid byte size %q", value)
	}
	return size, nil
}
