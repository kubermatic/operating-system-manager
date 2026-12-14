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

package ospe

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"k8c.io/operating-system-manager/deploy/osps"
	"k8c.io/operating-system-manager/pkg/admission/operatingsystemprofile/validation"
	osmv1alpha1 "k8c.io/operating-system-manager/pkg/crd/osm/v1alpha1"

	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"
)

func loadDefaultOSP(t *testing.T, name string) *osmv1alpha1.OperatingSystemProfile {
	t.Helper()

	raw, err := osps.FS.ReadFile("default/" + name + ".yaml")
	if err != nil {
		t.Fatalf("failed to read %s: %v", name, err)
	}
	osp := &osmv1alpha1.OperatingSystemProfile{}
	if err := yaml.UnmarshalStrict(raw, osp); err != nil {
		t.Fatalf("failed to parse %s: %v", name, err)
	}
	return osp
}

func TestDefaultOSPsHaveCallSites(t *testing.T) {
	for _, name := range supportedBaseOSPs {
		t.Run(name, func(t *testing.T) {
			osp := loadDefaultOSP(t, name)

			bootCfg, bootstrap := findFile(&osp.Spec, bootstrapScript)
			if bootCfg != &osp.Spec.BootstrapConfig {
				t.Fatalf("%s is not in bootstrapConfig", bootstrapScript)
			}
			proxy := strings.Index(bootstrap, `template "configureProxyScript"`)
			preBootstrap := callSiteIndex(t, bootstrap, hookPointPreBootstrap)
			if proxy < 0 || preBootstrap < proxy {
				t.Fatalf("preBootstrap call site must come after the proxy step")
			}

			setupCfg, _ := findFile(&osp.Spec, setupScript)
			if setupCfg != &osp.Spec.ProvisioningConfig {
				t.Fatalf("%s is not in provisioningConfig", setupScript)
			}
			previous := map[string]int{}
			for _, point := range hookPoints {
				switch target := point.target.(type) {
				case scriptCallSite:
					_, script := findFile(&osp.Spec, target.path)
					i := callSiteIndex(t, script, point.name)
					if last, ok := previous[target.path]; ok && i <= last {
						t.Fatalf("call site %s is out of order in %s", point.name, target.path)
					}
					previous[target.path] = i
				case unitDropIn:
					if cfg, _ := findFile(&osp.Spec, systemdUnitDir+target.unitName); cfg == nil {
						t.Fatalf("%s not found for hook %s", target.unitName, point.name)
					}
				default:
					t.Fatalf("hook %s has an unknown target %T", point.name, target)
				}
			}
		})
	}
}

// callSiteIndex returns the position of the only call site for point in script.
func callSiteIndex(t *testing.T, script, point string) int {
	t.Helper()

	line := "if [ -x /opt/bin/ospe-run ]; then /opt/bin/ospe-run --point " + point + "; fi"
	if count := strings.Count(script, line); count != 1 {
		t.Fatalf("expected 1 call site for %s, found %d", point, count)
	}
	return strings.Index(script, line)
}

// TestCallSiteAnchors pins where each call site sits relative to the base's own steps. Ubuntu and Flatcar
// differ: Flatcar installs no packages and downloads crictl, CNI and the kubelet only after
// afterContainerRuntime, and its bootstrap reboots after preBootstrap.
func TestCallSiteAnchors(t *testing.T) {
	type anchor struct {
		point  string
		script string
		after  []string
		before []string
	}

	const (
		proxy          = `template "configureProxyScript"`
		hostCABundle   = `template "configureHostCABundle"`
		downloads      = `template "safeDownloadBinariesScript"`
		kubeletConfig  = `secrets/{{ .BootstrapKubeconfigSecretName }}`
		startKubelet   = "systemctl enable --now kubelet\n"
		disableSetup   = "systemctl disable setup.service"
		ubuntuPackages = "apt-get -o Dpkg::Options"
	)

	tests := map[string][]anchor{
		"osp-ubuntu": {
			// After the Hetzner DNS fallback, so hooks there can resolve names.
			{hookPointPreBootstrap, bootstrapScript, []string{proxy, "FallbackDNS="}, []string{`secrets/{{ .SecretName }}`}},
			{hookPointAfterPackages, setupScript, []string{hostCABundle, ubuntuPackages}, []string{downloads}},
			{hookPointAfterContainerRuntime, setupScript, []string{downloads, `template "containerRuntimeInstallation"`}, []string{kubeletConfig}},
			{hookPointBeforeKubeletStart, setupScript, []string{kubeletConfig}, []string{startKubelet}},
			{hookPointPostProvisioning, setupScript, []string{startKubelet}, []string{disableSetup}},
		},
		"osp-flatcar": {
			{hookPointPreBootstrap, bootstrapScript, []string{proxy}, []string{"/usr/share/oem/config.ign", "\nreboot"}},
			{hookPointAfterPackages, setupScript, []string{hostCABundle}, []string{"systemctl restart containerd"}},
			{hookPointAfterContainerRuntime, setupScript, []string{"systemctl restart containerd"}, []string{downloads, kubeletConfig}},
			{hookPointBeforeKubeletStart, setupScript, []string{downloads, kubeletConfig}, []string{startKubelet}},
			{hookPointPostProvisioning, setupScript, []string{startKubelet}, []string{disableSetup}},
		},
	}

	for name, anchors := range tests {
		t.Run(name, func(t *testing.T) {
			osp := loadDefaultOSP(t, name)
			for _, a := range anchors {
				_, script := findFile(&osp.Spec, a.script)
				callSite := callSiteIndex(t, script, a.point)
				for _, step := range a.after {
					if i := strings.Index(script, step); i < 0 || i > callSite {
						t.Errorf("%s: call site must come after %q (found at %d, call site at %d)", a.point, step, i, callSite)
					}
				}
				for _, step := range a.before {
					if i := strings.Index(script, step); i < 0 || i < callSite {
						t.Errorf("%s: call site must come before %q (found at %d, call site at %d)", a.point, step, i, callSite)
					}
				}
			}
		})
	}
}

// TestFlatcarCloudInitHasNoCallSites documents that osp-flatcar-cloud-init does not support hooks.
func TestFlatcarCloudInitHasNoCallSites(t *testing.T) {
	_, err := Render(loadDefaultOSP(t, "osp-flatcar-cloud-init"), newOSPExtension(osmv1alpha1.OperatingSystemProfileExtensionSpec{
		Hooks: &osmv1alpha1.Hooks{AfterPackages: hook("true")},
	}))
	if reason := renderReason(t, err); reason != osmv1alpha1.ExtensionReasonHookPointNotFound {
		t.Errorf("got reason %s, want %s", reason, osmv1alpha1.ExtensionReasonHookPointNotFound)
	}
}

// TestUnitsOnlyOnFlatcar: Flatcar bases accept extension units, other bases are rejected by the OSP validation.
func TestUnitsOnlyOnFlatcar(t *testing.T) {
	unit := osmv1alpha1.ExtensionUnit{Unit: osmv1alpha1.Unit{Name: "corp-agent.service", Content: ptr.To("[Service]\nExecStart=/bin/true\n")}}

	for name, wantValid := range map[string]bool{"osp-flatcar": true, "osp-ubuntu": false} {
		t.Run(name, func(t *testing.T) {
			spec, err := Render(loadDefaultOSP(t, name), newOSPExtension(osmv1alpha1.OperatingSystemProfileExtensionSpec{
				Units: []osmv1alpha1.ExtensionUnit{unit},
			}))
			if err != nil {
				t.Fatalf("render failed: %v", err)
			}
			err = validation.ValidateOperatingSystemProfile(&osmv1alpha1.OperatingSystemProfile{Spec: *spec})
			if (err == nil) != wantValid {
				t.Errorf("validation error = %v, want valid = %t", err, wantValid)
			}
		})
	}
}

// TestBaseRefRuleMatchesSupportedBases keeps the CEL rule on spec.baseRef and supportedBaseOSPs in sync.
func TestBaseRefRuleMatchesSupportedBases(t *testing.T) {
	crd, err := os.ReadFile("../../../deploy/crd/operatingsystemmanager.k8c.io_operatingsystemprofileextensions.yaml")
	if err != nil {
		t.Fatal(err)
	}
	rule := regexp.MustCompile(`self\.name in \[([^\]]*)\]`).FindSubmatch(crd)
	if rule == nil {
		t.Fatal("CEL rule restricting spec.baseRef.name not found in the CRD")
	}
	var names []string
	for _, quoted := range regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(rule[1], -1) {
		names = append(names, string(quoted[1]))
	}
	if !slices.Equal(names, supportedBaseOSPs) {
		t.Errorf("CEL rule allows %v, supportedBaseOSPs is %v", names, supportedBaseOSPs)
	}
}
