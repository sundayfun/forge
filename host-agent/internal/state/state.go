package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
)

type Identity struct {
	NodeName string `json:"nodeName"`
	NodeUID  string `json:"nodeUID"`
	Endpoint string `json:"endpoint"`
}

type Operation struct {
	agentv1.OperationReport
}

func EnsureDirectory(directory string) error {
	return os.MkdirAll(directory, 0o700)
}

func LoadIdentity(directory string) (Identity, error) {
	var identity Identity
	err := readJSON(filepath.Join(directory, "identity.json"), &identity)
	return identity, err
}

func SaveIdentity(directory string, identity Identity) error {
	return writeJSON(filepath.Join(directory, "identity.json"), identity)
}

func LoadOperation(directory string) (*Operation, error) {
	var operation Operation
	err := readJSON(filepath.Join(directory, "operation.json"), &operation)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return &operation, err
}

func SaveOperation(directory string, operation *Operation) error {
	return writeJSON(filepath.Join(directory, "operation.json"), operation)
}

func WriteFile(directory, name string, data []byte) error {
	if err := EnsureDirectory(directory); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(directory, name), data)
}

func ReadFile(directory, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(directory, name))
}

func readJSON(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	return nil
}

func writeJSON(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return atomicWrite(path, raw)
}

func atomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".forge-agent-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
