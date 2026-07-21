package command

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type clientConfig struct {
	API, Token string
	client     *http.Client
}

func Execute() error {
	cfg := &clientConfig{API: envOr("FORGE_API", "http://127.0.0.1:8080"), Token: os.Getenv("FORGE_API_TOKEN"), client: &http.Client{Timeout: 30 * time.Second}}
	root := &cobra.Command{Use: "forge", Short: "Manage Forge GPU workload clusters"}
	root.PersistentFlags().StringVar(&cfg.API, "api", cfg.API, "Forge API base URL")
	root.PersistentFlags().StringVar(&cfg.Token, "token", cfg.Token, "Forge API bearer token")
	root.AddCommand(tenantCommand(cfg), nodeCommand(cfg), profileCommand(cfg), clusterCommand(cfg), nodePoolCommand(cfg), trainCommand(cfg), modelCommand(cfg))
	return root.Execute()
}

func tenantCommand(cfg *clientConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "tenant", Short: "Manage tenants"}
	var training, inference int32
	create := &cobra.Command{Use: "create NAME", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodPost, "/v1/tenants", map[string]any{"metadata": map[string]any{"name": args[0]}, "spec": map[string]any{"trainingGPUQuota": training, "inferenceGPUQuota": inference}})
	}}
	create.Flags().Int32Var(&training, "training-gpus", 1, "training GPU quota")
	create.Flags().Int32Var(&inference, "inference-gpus", 1, "inference GPU quota")
	cmd.AddCommand(create, getCommand(cfg, "list", "/v1/tenants"), getNamedCommand(cfg, "get NAME", "/v1/tenants/%s"), deleteNamedCommand(cfg, "delete NAME", "/v1/tenants/%s"))
	return cmd
}

func nodeCommand(cfg *clientConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "node", Short: "Manage underlay GPU nodes"}
	var address string
	var enabled bool
	var placementLabels map[string]string
	register := &cobra.Command{Use: "register NAME", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodPost, "/v1/gpu-nodes", map[string]any{"metadata": map[string]any{"name": args[0]}, "spec": map[string]any{"address": address, "enabled": enabled, "placementLabels": placementLabels}})
	}}
	register.Flags().StringVar(&address, "address", "", "host management address (required)")
	register.Flags().BoolVar(&enabled, "enabled", true, "make the node eligible for assignment")
	register.Flags().StringToStringVar(&placementLabels, "label", nil, "placement label in key=value form (repeatable)")
	_ = register.MarkFlagRequired("address")
	enrollment := &cobra.Command{Use: "enrollment", Short: "Manage one-time host enrollment bundles"}
	var enrollmentOutput string
	var overwrite bool
	createEnrollment := &cobra.Command{Use: "create NAME", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		if enrollmentOutput == "" || enrollmentOutput == "-" {
			return fmt.Errorf("--output must be a file path")
		}
		return cfg.downloadSecret(http.MethodPost, fmt.Sprintf("/v1/gpu-nodes/%s/enrollments", args[0]), enrollmentOutput, overwrite)
	}}
	createEnrollment.Flags().StringVarP(&enrollmentOutput, "output", "o", "", "enrollment bundle output path (required)")
	createEnrollment.Flags().BoolVar(&overwrite, "force", false, "overwrite an existing output file")
	_ = createEnrollment.MarkFlagRequired("output")
	enrollment.AddCommand(createEnrollment)
	var acknowledge bool
	forceDetach := &cobra.Command{Use: "force-detach NAME", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		if !acknowledge {
			return fmt.Errorf("--acknowledge-unsafe-reuse is required")
		}
		return cfg.request(http.MethodPost, fmt.Sprintf("/v1/gpu-nodes/%s/force-detach", args[0]), map[string]bool{"acknowledgeUnsafeReuse": true})
	}}
	forceDetach.Flags().BoolVar(&acknowledge, "acknowledge-unsafe-reuse", false, "acknowledge that the node will remain quarantined")
	cmd.AddCommand(register, newNodeInitCommand(cfg), enrollment, forceDetach, getCommand(cfg, "list", "/v1/gpu-nodes"), getNamedCommand(cfg, "get NAME", "/v1/gpu-nodes/%s"))
	return cmd
}

func (cfg *clientConfig) downloadSecret(method, path, output string, overwrite bool) error {
	request, err := http.NewRequest(method, strings.TrimSuffix(cfg.API, "/")+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	if cfg.Token != "" {
		request.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	response, err := cfg.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("Forge API returned %s: %s", response.Status, strings.TrimSpace(string(payload)))
	}
	if info, statErr := os.Lstat(output); statErr == nil && overwrite && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("refusing to overwrite non-regular output file %s", output)
	} else if statErr != nil && !os.IsNotExist(statErr) {
		return statErr
	}
	flags := os.O_WRONLY | os.O_CREATE
	if overwrite {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_EXCL
	}
	file, err := os.OpenFile(output, flags, 0o600)
	if err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(payload); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote enrollment bundle to %s\n", output)
	return nil
}

func profileCommand(cfg *clientConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "profile", Short: "Manage inference profiles"}
	var engine, runtimeName, image string
	var gpus, tensor int32
	var local bool
	create := &cobra.Command{Use: "create NAME", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodPost, "/v1/inference-profiles", map[string]any{"metadata": map[string]any{"name": args[0]}, "spec": map[string]any{"engine": engine, "runtime": runtimeName, "image": image, "gpusPerReplica": gpus, "tensorParallelism": tensor, "localSimulation": local}})
	}}
	create.Flags().StringVar(&engine, "engine", "KServe", "KServe or LLMD")
	create.Flags().StringVar(&runtimeName, "runtime", "custom", "serving runtime")
	create.Flags().StringVar(&image, "image", "forge-runtime-sim:dev", "runtime image")
	create.Flags().Int32Var(&gpus, "gpus", 1, "GPUs per replica")
	create.Flags().Int32Var(&tensor, "tensor-parallelism", 1, "tensor parallelism")
	create.Flags().BoolVar(&local, "local-simulation", false, "use the local runtime simulator")
	cmd.AddCommand(create, getCommand(cfg, "list", "/v1/inference-profiles"), getNamedCommand(cfg, "get NAME", "/v1/inference-profiles/%s"))
	return cmd
}

func clusterCommand(cfg *clientConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "cluster", Short: "Manage workload clusters"}
	var purpose, kubernetesVersion, podCIDR, serviceCIDR, artifactStore string
	create := &cobra.Command{Use: "create TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		switch strings.ToLower(purpose) {
		case "training":
			purpose = "Training"
		case "inference":
			purpose = "Inference"
		default:
			return fmt.Errorf("purpose must be training or inference")
		}
		return cfg.request(http.MethodPost, fmt.Sprintf("/v1/tenants/%s/clusters", args[0]), map[string]any{"metadata": map[string]any{"name": args[1]}, "spec": map[string]any{"purpose": purpose, "artifactStoreRef": artifactStore, "kubernetesVersion": kubernetesVersion, "network": map[string]any{"podCIDR": podCIDR, "serviceCIDR": serviceCIDR}, "addons": map[string]any{"cni": "Flannel", "runtimeProfile": "LocalSim"}}})
	}}
	create.Flags().StringVar(&purpose, "purpose", "training", "training or inference")
	create.Flags().StringVar(&kubernetesVersion, "kubernetes-version", "v1.36.2", "immutable workload Kubernetes version")
	create.Flags().StringVar(&podCIDR, "pod-cidr", "10.244.0.0/16", "workload pod CIDR")
	create.Flags().StringVar(&serviceCIDR, "service-cidr", "10.96.0.0/12", "workload service CIDR")
	create.Flags().StringVar(&artifactStore, "artifact-store", "", "ArtifactStore name")
	list := &cobra.Command{Use: "list TENANT", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodGet, fmt.Sprintf("/v1/tenants/%s/clusters", args[0]), nil)
	}}
	get := &cobra.Command{Use: "get TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodGet, fmt.Sprintf("/v1/tenants/%s/clusters/%s", args[0], args[1]), nil)
	}}
	remove := &cobra.Command{Use: "delete TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodDelete, fmt.Sprintf("/v1/tenants/%s/clusters/%s", args[0], args[1]), nil)
	}}
	var output string
	kubeconfig := &cobra.Command{Use: "kubeconfig TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.download(fmt.Sprintf("/v1/tenants/%s/clusters/%s/kubeconfig", args[0], args[1]), output)
	}}
	kubeconfig.Flags().StringVarP(&output, "output", "o", "-", "output path, or - for stdout")
	cmd.AddCommand(create, list, get, remove, kubeconfig)
	return cmd
}

func nodePoolCommand(cfg *clientConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "nodepool", Short: "Manage workload-cluster overlay node pools"}
	var replicas, cpus, gpus int32
	var memory, disk, architecture, gpuModel, hostClass string
	var selectorLabels map[string]string
	var simulatedGPU bool
	create := &cobra.Command{Use: "create TENANT CLUSTER NAME", Args: cobra.ExactArgs(3), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodPost, fmt.Sprintf("/v1/tenants/%s/clusters/%s/node-pools", args[0], args[1]), map[string]any{"metadata": map[string]any{"name": args[2]}, "spec": map[string]any{"hostClassRef": hostClass, "replicas": replicas, "selector": map[string]any{"matchLabels": selectorLabels}, "resources": map[string]any{"cpus": cpus, "memory": memory, "disk": disk, "architecture": architecture}, "gpu": map[string]any{"model": gpuModel, "count": gpus, "simulated": simulatedGPU}}})
	}}
	create.Flags().StringVar(&hostClass, "host-class", "lima", "HostClass used to provision nodes")
	create.Flags().StringToStringVar(&selectorLabels, "selector", nil, "placement selector in key=value form (repeatable)")
	create.Flags().Int32Var(&replicas, "replicas", 1, "number of overlay nodes")
	create.Flags().Int32Var(&cpus, "cpus", 2, "virtual CPUs per node")
	create.Flags().StringVar(&memory, "memory", "4Gi", "memory per node")
	create.Flags().StringVar(&disk, "disk", "20Gi", "disk per node")
	create.Flags().StringVar(&architecture, "architecture", "native", "amd64, arm64, or native")
	create.Flags().StringVar(&gpuModel, "gpu-model", "", "exact NVIDIA model; empty matches any model")
	create.Flags().Int32Var(&gpus, "gpus", 0, "GPUs per node")
	create.Flags().BoolVar(&simulatedGPU, "simulated-gpu", false, "describe a simulated GPU")
	list := &cobra.Command{Use: "list TENANT CLUSTER", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodGet, fmt.Sprintf("/v1/tenants/%s/clusters/%s/node-pools", args[0], args[1]), nil)
	}}
	get := &cobra.Command{Use: "get TENANT CLUSTER NAME", Args: cobra.ExactArgs(3), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodGet, fmt.Sprintf("/v1/tenants/%s/clusters/%s/node-pools/%s", args[0], args[1], args[2]), nil)
	}}
	var scaleReplicas int32
	scale := &cobra.Command{Use: "scale TENANT CLUSTER NAME", Args: cobra.ExactArgs(3), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodPut, fmt.Sprintf("/v1/tenants/%s/clusters/%s/node-pools/%s/scale", args[0], args[1], args[2]), map[string]any{"replicas": scaleReplicas})
	}}
	scale.Flags().Int32Var(&scaleReplicas, "replicas", 1, "new node count")
	remove := &cobra.Command{Use: "delete TENANT CLUSTER NAME", Args: cobra.ExactArgs(3), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodDelete, fmt.Sprintf("/v1/tenants/%s/clusters/%s/node-pools/%s", args[0], args[1], args[2]), nil)
	}}
	cmd.AddCommand(create, list, get, scale, remove)
	return cmd
}

func trainCommand(cfg *clientConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "train", Short: "Manage training runs"}
	var cluster, image, output string
	var nodes, gpus int32
	submit := &cobra.Command{Use: "submit TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodPost, fmt.Sprintf("/v1/tenants/%s/training-runs", args[0]), map[string]any{"metadata": map[string]any{"name": args[1]}, "spec": map[string]any{"clusterRef": cluster, "image": image, "nodes": nodes, "gpusPerNode": gpus, "outputURI": output}})
	}}
	submit.Flags().StringVar(&cluster, "cluster", "", "training WorkloadCluster name (required)")
	submit.Flags().StringVar(&image, "image", "forge-runtime-sim:dev", "training image")
	submit.Flags().StringVar(&output, "output", "artifact://model", "artifact output URI")
	submit.Flags().Int32Var(&nodes, "nodes", 1, "worker nodes")
	submit.Flags().Int32Var(&gpus, "gpus-per-node", 1, "GPUs per node")
	_ = submit.MarkFlagRequired("cluster")
	status := &cobra.Command{Use: "status TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodGet, fmt.Sprintf("/v1/tenants/%s/training-runs/%s", args[0], args[1]), nil)
	}}
	cancel := &cobra.Command{Use: "cancel TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodDelete, fmt.Sprintf("/v1/tenants/%s/training-runs/%s", args[0], args[1]), nil)
	}}
	cmd.AddCommand(submit, status, cancel)
	return cmd
}

func modelCommand(cfg *clientConfig) *cobra.Command {
	cmd := &cobra.Command{Use: "model", Short: "Manage model deployments"}
	var cluster, profile, modelURI string
	var replicas int32
	deploy := &cobra.Command{Use: "deploy TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodPost, fmt.Sprintf("/v1/tenants/%s/model-deployments", args[0]), map[string]any{"metadata": map[string]any{"name": args[1]}, "spec": map[string]any{"clusterRef": cluster, "profileRef": profile, "modelURI": modelURI, "replicas": replicas}})
	}}
	deploy.Flags().StringVar(&cluster, "cluster", "", "inference WorkloadCluster name (required)")
	deploy.Flags().StringVar(&profile, "profile", "predictive-smoke", "inference profile")
	deploy.Flags().StringVar(&modelURI, "model", "artifact://model", "model URI")
	deploy.Flags().Int32Var(&replicas, "replicas", 1, "replica count")
	_ = deploy.MarkFlagRequired("cluster")
	status := &cobra.Command{Use: "status TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodGet, fmt.Sprintf("/v1/tenants/%s/model-deployments/%s", args[0], args[1]), nil)
	}}
	remove := &cobra.Command{Use: "delete TENANT NAME", Args: cobra.ExactArgs(2), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodDelete, fmt.Sprintf("/v1/tenants/%s/model-deployments/%s", args[0], args[1]), nil)
	}}
	cmd.AddCommand(deploy, status, remove)
	return cmd
}

func getCommand(cfg *clientConfig, use, path string) *cobra.Command {
	return &cobra.Command{Use: use, RunE: func(_ *cobra.Command, _ []string) error { return cfg.request(http.MethodGet, path, nil) }}
}
func getNamedCommand(cfg *clientConfig, use, path string) *cobra.Command {
	return &cobra.Command{Use: use, Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodGet, fmt.Sprintf(path, args[0]), nil)
	}}
}
func deleteNamedCommand(cfg *clientConfig, use, path string) *cobra.Command {
	return &cobra.Command{Use: use, Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		return cfg.request(http.MethodDelete, fmt.Sprintf(path, args[0]), nil)
	}}
}

func (cfg *clientConfig) request(method, path string, body any) error {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(payload)
	}
	request, err := http.NewRequest(method, strings.TrimSuffix(cfg.API, "/")+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", fmt.Sprintf("forge-cli-%d", time.Now().UnixNano()))
	}
	if cfg.Token != "" {
		request.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	response, err := cfg.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, _ := io.ReadAll(response.Body)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("Forge API returned %s: %s", response.Status, strings.TrimSpace(string(payload)))
	}
	if len(payload) == 0 {
		fmt.Println("ok")
		return nil
	}
	var value any
	if json.Unmarshal(payload, &value) == nil {
		pretty, _ := json.MarshalIndent(value, "", "  ")
		fmt.Println(string(pretty))
		return nil
	}
	fmt.Print(string(payload))
	return nil
}

func (cfg *clientConfig) download(path, output string) error {
	request, err := http.NewRequest(http.MethodGet, strings.TrimSuffix(cfg.API, "/")+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/yaml")
	if cfg.Token != "" {
		request.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	response, err := cfg.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("Forge API returned %s: %s", response.Status, strings.TrimSpace(string(payload)))
	}
	if output == "" || output == "-" {
		_, err = os.Stdout.Write(payload)
		return err
	}
	if err := os.WriteFile(output, payload, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(output, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote kubeconfig to %s\n", output)
	return nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
