/*
Copyright 2026 The Operating System Manager contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package osc

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	mcbootstrap "k8c.io/machine-controller/sdk/bootstrap"
	mcnet "k8c.io/machine-controller/sdk/net"
	"k8c.io/machine-controller/sdk/providerconfig"
	"k8c.io/operating-system-manager/pkg/containerruntime"
	"k8c.io/operating-system-manager/pkg/controllers/osc/resources"
	"k8c.io/operating-system-manager/pkg/controllers/ospe"
	osmv1alpha1 "k8c.io/operating-system-manager/pkg/crd/osm/v1alpha1"
	"k8c.io/operating-system-manager/pkg/generator"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

// TestExtensionContentSurvivesFileTemplating renders a generated OSP through the OSC file templating,
// which parses every file as a Go template, and checks extension content comes out unchanged.
func TestOSPExtensionContentSurvivesFileTemplating(t *testing.T) {
	const goTemplateCommand = `crictl inspecti -o go-template --template '{{.status.id}}' pause`

	kubeconfig, err := clientcmd.Load([]byte(clusterInfoKubeconfig))
	if err != nil {
		t.Fatalf("failed to load bootstrap kubeconfig: %v", err)
	}
	containerRuntimeConfig, err := containerruntime.BuildConfig(containerruntime.Opts{ContainerRuntime: "containerd", PauseImage: "registry.k8s.io/pause:3.10"})
	if err != nil {
		t.Fatalf("failed to build container runtime config: %v", err)
	}

	for _, tc := range []struct {
		osp string
		os  providerconfig.OperatingSystem
	}{
		{"osp-ubuntu", providerconfig.OperatingSystemUbuntu},
		{"osp-flatcar", providerconfig.OperatingSystemFlatcar},
	} {
		t.Run(tc.osp, func(t *testing.T) {
			base := &osmv1alpha1.OperatingSystemProfile{}
			if err := loadFile(base, defaultOSPPathPrefix+tc.osp+".yaml"); err != nil {
				t.Fatalf("failed to load base: %v", err)
			}
			ospExtension := &osmv1alpha1.OperatingSystemProfileExtension{
				ObjectMeta: metav1.ObjectMeta{Name: "corp"},
				Spec: osmv1alpha1.OperatingSystemProfileExtensionSpec{
					BaseRef: corev1.LocalObjectReference{Name: tc.osp},
					Files: []osmv1alpha1.ExtensionFile{{File: osmv1alpha1.File{
						Path:    "/etc/corp/template.txt",
						Content: osmv1alpha1.FileContent{Inline: &osmv1alpha1.FileContentInline{Data: "{{ .KubeVersion }}\n"}},
					}}},
					Hooks: &osmv1alpha1.Hooks{
						PreBootstrap:          &osmv1alpha1.Hook{Commands: []string{"true"}},
						AfterContainerRuntime: &osmv1alpha1.Hook{Commands: []string{goTemplateCommand}},
					},
				},
			}
			spec, err := ospe.Render(base, ospExtension)
			if err != nil {
				t.Fatalf("render failed: %v", err)
			}
			generated := &osmv1alpha1.OperatingSystemProfile{ObjectMeta: metav1.ObjectMeta{Name: "ospe-corp", Namespace: "kube-system"}, Spec: *spec}

			md := generateMachineDeployment(t, "ospe", "kube-system", generated.Name, defaultKubeletVersion,
				tc.os, "aws", runtime.RawExtension{Raw: []byte(`{"availabilityZone":"eu-central-1b","vpcId":"vpc","subnetID":"subnet"}`)}, nil, mcnet.IPFamilyIPv4)
			osc, err := resources.GenerateOperatingSystemConfig(md, generated, kubeconfig, "bootstrap-token", "test-token", "ospe-config",
				"kube-system", dummyCACert, "", []net.IP{net.ParseIP("10.0.0.10")}, "containerd", true, "", "", "", containerRuntimeConfig, nil)
			if err != nil {
				t.Fatalf("OSC rendering failed: %v", err)
			}

			rendered := map[string]string{}
			for _, file := range append(osc.Spec.BootstrapConfig.Files, osc.Spec.ProvisioningConfig.Files...) {
				rendered[file.Path] = file.Content.Inline.Data
			}

			if got := rendered["/etc/corp/template.txt"]; got != "{{ .KubeVersion }}\n" {
				t.Errorf("extension file was templated: %q", got)
			}
			if got := rendered["/opt/ospe/hooks/afterContainerRuntime"]; !strings.Contains(got, "\n"+goTemplateCommand+"\n") {
				t.Errorf("hook command was templated: %q", got)
			}
			if !strings.Contains(rendered["/opt/bin/ospe-run"], "ospe-run --point NAME") {
				t.Error("runner missing from the bootstrap phase")
			}
			for _, point := range []string{"preProvisioning", "afterPackages", "afterContainerRuntime", "beforeKubeletStart", "postProvisioning"} {
				line := "\nif [ -x /opt/bin/ospe-run ]; then /opt/bin/ospe-run --point " + point + "; fi\n"
				if !strings.Contains(rendered["/opt/bin/setup"], line) {
					t.Errorf("rendered setup script lacks the %s call site on its own line", point)
				}
			}
			if !strings.Contains(rendered["/opt/bin/bootstrap"], "\nif [ -x /opt/bin/ospe-run ]; then /opt/bin/ospe-run --point preBootstrap; fi\n") {
				t.Error("rendered bootstrap script lacks the preBootstrap call site on its own line")
			}
		})
	}
}

// userDataFile is one file as it appears in the user-data a machine receives.
type userDataFile struct {
	mode    string
	content string
}

// TestOSPExtensionUserData renders an extension down to the user-data secrets. Ubuntu gets cloud-init
// write_files, Flatcar gets Ignition JSON; on Flatcar setup.service is a systemd unit and the bootstrap
// reboots, so preBootstrap and the runner must be in the bootstrap user-data.
func TestOSPExtensionUserData(t *testing.T) {
	const goTemplateCommand = `crictl inspecti -o go-template --template '{{.status.id}}' pause`

	kubeconfig, err := clientcmd.Load([]byte(clusterInfoKubeconfig))
	if err != nil {
		t.Fatalf("failed to load bootstrap kubeconfig: %v", err)
	}
	containerRuntimeConfig, err := containerruntime.BuildConfig(containerruntime.Opts{ContainerRuntime: "containerd", PauseImage: "registry.k8s.io/pause:3.10"})
	if err != nil {
		t.Fatalf("failed to build container runtime config: %v", err)
	}

	for _, tc := range []struct {
		osp             string
		os              providerconfig.OperatingSystem
		executableMode  string
		parse           func(*testing.T, []byte) (map[string]userDataFile, []string)
		setupIsUnitFile bool
	}{
		{"osp-ubuntu", providerconfig.OperatingSystemUbuntu, "0755", parseCloudInit, false},
		{"osp-flatcar", providerconfig.OperatingSystemFlatcar, "493", parseIgnition, true},
	} {
		t.Run(tc.osp, func(t *testing.T) {
			base := &osmv1alpha1.OperatingSystemProfile{}
			if err := loadFile(base, defaultOSPPathPrefix+tc.osp+".yaml"); err != nil {
				t.Fatalf("failed to load base: %v", err)
			}
			spec, err := ospe.Render(base, &osmv1alpha1.OperatingSystemProfileExtension{
				ObjectMeta: metav1.ObjectMeta{Name: "corp"},
				Spec: osmv1alpha1.OperatingSystemProfileExtensionSpec{
					BaseRef: corev1.LocalObjectReference{Name: tc.osp},
					Hooks: &osmv1alpha1.Hooks{
						PreBootstrap:          &osmv1alpha1.Hook{Commands: []string{"echo preBootstrap"}},
						AfterContainerRuntime: &osmv1alpha1.Hook{Commands: []string{goTemplateCommand}},
						PreKubelet:            &osmv1alpha1.Hook{Commands: []string{"true"}},
					},
				},
			})
			if err != nil {
				t.Fatalf("render failed: %v", err)
			}
			generated := &osmv1alpha1.OperatingSystemProfile{ObjectMeta: metav1.ObjectMeta{Name: "ospe-corp", Namespace: "kube-system"}, Spec: *spec}

			md := generateMachineDeployment(t, "ospe", "kube-system", generated.Name, defaultKubeletVersion,
				tc.os, "aws", runtime.RawExtension{Raw: []byte(`{"availabilityZone":"eu-central-1b","vpcId":"vpc","subnetID":"subnet"}`)}, nil, mcnet.IPFamilyIPv4)
			osc, err := resources.GenerateOperatingSystemConfig(md, generated, kubeconfig, "bootstrap-token", "test-token", "ospe-config",
				"kube-system", dummyCACert, "", []net.IP{net.ParseIP("10.0.0.10")}, "containerd", true, "", "", "", containerRuntimeConfig, nil)
			if err != nil {
				t.Fatalf("OSC rendering failed: %v", err)
			}

			userData := func(config *osmv1alpha1.OSCConfig, secretType mcbootstrap.CloudConfigSecret) (map[string]userDataFile, []string) {
				raw, err := generator.NewDefaultCloudConfigGenerator("").Generate(config, osc.Spec.ProvisioningUtility, osc.Spec.OSName, osc.Spec.CloudProvider.Name, *md, secretType)
				if err != nil {
					t.Fatalf("%s user-data generation failed: %v", secretType, err)
				}
				return tc.parse(t, raw)
			}
			bootstrapFiles, _ := userData(&osc.Spec.BootstrapConfig, mcbootstrap.BootstrapCloudConfig)
			provisioningFiles, provisioningUnits := userData(&osc.Spec.ProvisioningConfig, resources.ProvisioningCloudConfig)

			// preBootstrap runs before the provisioning user-data is fetched (and, on Flatcar, before the reboot).
			for _, path := range []string{"/opt/ospe/hooks/preBootstrap", "/opt/bin/ospe-run"} {
				file, ok := bootstrapFiles[path]
				if !ok {
					t.Fatalf("%s missing from the bootstrap user-data", path)
				}
				if file.mode != tc.executableMode {
					t.Errorf("%s has mode %s, want %s", path, file.mode, tc.executableMode)
				}
			}
			if _, ok := provisioningFiles["/opt/bin/ospe-run"]; ok {
				t.Error("runner must be written once, in the bootstrap user-data")
			}

			hook, ok := provisioningFiles["/opt/ospe/hooks/afterContainerRuntime"]
			if !ok {
				t.Fatal("afterContainerRuntime hook missing from the provisioning user-data")
			}
			if !slices.Contains(strings.Split(hook.content, "\n"), goTemplateCommand) {
				t.Errorf("hook command changed on its way to the user-data: %q", hook.content)
			}
			if hook.mode != tc.executableMode {
				t.Errorf("hook has mode %s, want %s", hook.mode, tc.executableMode)
			}
			if !strings.Contains(provisioningFiles["/etc/systemd/system/kubelet.service.d/99-ospe-hooks.conf"].content, "ExecStartPre=/opt/bin/ospe-run --point preKubelet") {
				t.Error("preKubelet drop-in missing from the provisioning user-data")
			}
			if !strings.Contains(provisioningFiles["/opt/bin/setup"].content, "/opt/bin/ospe-run --point afterContainerRuntime") {
				t.Error("setup script in the user-data lacks the call site")
			}

			// Flatcar starts setup as an Ignition systemd unit; Ubuntu writes the unit as a file.
			_, setupFile := provisioningFiles["/etc/systemd/system/setup.service"]
			setupUnit := slices.Contains(provisioningUnits, "setup.service")
			if setupUnit != tc.setupIsUnitFile || setupFile == tc.setupIsUnitFile {
				t.Errorf("setup.service: as unit = %t, as file = %t", setupUnit, setupFile)
			}
		})
	}
}

func parseCloudInit(t *testing.T, raw []byte) (map[string]userDataFile, []string) {
	t.Helper()

	var cloudConfig struct {
		WriteFiles []struct {
			Path        string `json:"path"`
			Permissions string `json:"permissions"`
			Encoding    string `json:"encoding"`
			Content     string `json:"content"`
		} `json:"write_files"`
	}
	if err := yaml.Unmarshal(raw, &cloudConfig); err != nil {
		t.Fatalf("user-data is not valid cloud-config YAML: %v", err)
	}

	files := map[string]userDataFile{}
	for _, file := range cloudConfig.WriteFiles {
		content := file.Content
		if file.Encoding == "b64" {
			decoded, err := base64.StdEncoding.DecodeString(content)
			if err != nil {
				t.Fatalf("%s: %v", file.Path, err)
			}
			content = string(decoded)
		}
		files[file.Path] = userDataFile{mode: file.Permissions, content: content}
	}
	return files, nil
}

func parseIgnition(t *testing.T, raw []byte) (map[string]userDataFile, []string) {
	t.Helper()

	var ignition struct {
		Storage struct {
			Files []struct {
				Path     string `json:"path"`
				Mode     int    `json:"mode"`
				Contents struct {
					Source string `json:"source"`
				} `json:"contents"`
			} `json:"files"`
		} `json:"storage"`
		Systemd struct {
			Units []struct {
				Name string `json:"name"`
			} `json:"units"`
		} `json:"systemd"`
	}
	if err := json.Unmarshal(raw, &ignition); err != nil {
		t.Fatalf("user-data is not valid Ignition JSON: %v", err)
	}

	files := map[string]userDataFile{}
	for _, file := range ignition.Storage.Files {
		content, err := decodeDataURL(file.Contents.Source)
		if err != nil {
			t.Fatalf("%s: %v", file.Path, err)
		}
		files[file.Path] = userDataFile{mode: strconv.Itoa(file.Mode), content: content}
	}
	var units []string
	for _, unit := range ignition.Systemd.Units {
		units = append(units, unit.Name)
	}
	return files, units
}

// decodeDataURL decodes the data: URLs Ignition uses for inline file contents.
func decodeDataURL(source string) (string, error) {
	header, data, ok := strings.Cut(strings.TrimPrefix(source, "data:"), ",")
	if !ok {
		return "", fmt.Errorf("not a data URL: %.40q", source)
	}
	if strings.HasSuffix(header, ";base64") {
		decoded, err := base64.StdEncoding.DecodeString(data)
		return string(decoded), err
	}
	return url.PathUnescape(data)
}
