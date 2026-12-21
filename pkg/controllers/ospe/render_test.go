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
	"bytes"
	"errors"
	"flag"
	"strings"
	"testing"
	"text/template"

	"k8c.io/operating-system-manager/pkg/admission/operatingsystemprofile/validation"
	osmv1alpha1 "k8c.io/operating-system-manager/pkg/crd/osm/v1alpha1"
	testUtil "k8c.io/operating-system-manager/pkg/test/util"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"
)

var update = flag.Bool("update", false, "update testdata files")

func hook(commands ...string) *osmv1alpha1.Hook {
	return &osmv1alpha1.Hook{Commands: commands}
}

func inlineFile(path, phase, data string) osmv1alpha1.ExtensionFile {
	return osmv1alpha1.ExtensionFile{
		File: osmv1alpha1.File{
			Path:        path,
			Permissions: 644,
			Content:     osmv1alpha1.FileContent{Inline: &osmv1alpha1.FileContentInline{Data: data}},
		},
		Phase: phase,
	}
}

func allHooks() *osmv1alpha1.Hooks {
	return &osmv1alpha1.Hooks{
		PreBootstrap:          hook("update-ca-certificates"),
		PreProvisioning:       hook("echo preProvisioning"),
		AfterPackages:         hook("echo afterPackages"),
		AfterContainerRuntime: &osmv1alpha1.Hook{Commands: []string{"crictl pull registry.example/pause:3.10"}, TimeoutSeconds: ptr.To[int32](120)},
		BeforeKubeletStart:    hook("echo beforeKubeletStart"),
		PostProvisioning:      hook("echo postProvisioning"),
		PreKubelet:            hook("test -s /usr/local/share/ca-certificates/corp-root.crt"),
	}
}

func newOSPExtension(spec osmv1alpha1.OperatingSystemProfileExtensionSpec) *osmv1alpha1.OperatingSystemProfileExtension {
	return &osmv1alpha1.OperatingSystemProfileExtension{
		ObjectMeta: metav1.ObjectMeta{Name: "corp-baseline", UID: "ext-uid", Generation: 1},
		Spec:       spec,
	}
}

func baselineSpec() osmv1alpha1.OperatingSystemProfileExtensionSpec {
	return osmv1alpha1.OperatingSystemProfileExtensionSpec{
		BaseRef: corev1.LocalObjectReference{Name: "osp-ubuntu"},
		Files: []osmv1alpha1.ExtensionFile{
			inlineFile("/usr/local/share/ca-certificates/corp-root.crt", osmv1alpha1.PhaseBootstrap, "-----BEGIN CERTIFICATE-----\n"),
			inlineFile("/etc/systemd/timesyncd.conf.d/50-corp-ntp.conf", "", "[Time]\nNTP=ntp1.corp.example\n"),
		},
		Hooks: allHooks(),
	}
}

func fileIn(cfg osmv1alpha1.OSPConfig, path string) *osmv1alpha1.File {
	for i := range cfg.Files {
		if cfg.Files[i].Path == path {
			return &cfg.Files[i]
		}
	}
	return nil
}

func countFile(spec *osmv1alpha1.OperatingSystemProfileSpec, path string) int {
	count := 0
	for _, cfg := range []osmv1alpha1.OSPConfig{spec.BootstrapConfig, spec.ProvisioningConfig} {
		if fileIn(cfg, path) != nil {
			count++
		}
	}
	return count
}

func mustRender(t *testing.T, base *osmv1alpha1.OperatingSystemProfile, ospExtension *osmv1alpha1.OperatingSystemProfileExtension) *osmv1alpha1.OperatingSystemProfileSpec {
	t.Helper()

	spec, err := Render(base, ospExtension)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	return spec
}

func renderReason(t *testing.T, err error) string {
	t.Helper()

	var renderErr *RenderError
	if !errors.As(err, &renderErr) {
		t.Fatalf("expected *RenderError, got %v", err)
	}
	return renderErr.Reason
}

func TestRenderAllHooksOnDefaultOSPs(t *testing.T) {
	for _, name := range supportedBaseOSPs {
		t.Run(name, func(t *testing.T) {
			base := loadDefaultOSP(t, name)
			spec := mustRender(t, base, newOSPExtension(baselineSpec()))

			if fileIn(spec.BootstrapConfig, "/usr/local/share/ca-certificates/corp-root.crt") == nil {
				t.Error("bootstrap-phase file is not in bootstrapConfig")
			}
			if fileIn(spec.ProvisioningConfig, "/etc/systemd/timesyncd.conf.d/50-corp-ntp.conf") == nil {
				t.Error("file without phase is not in provisioningConfig")
			}

			if fileIn(spec.BootstrapConfig, hooksDir+hookPointPreBootstrap) == nil {
				t.Error("preBootstrap hook is not next to /opt/bin/bootstrap")
			}
			for _, point := range hookPoints[1:] {
				if fileIn(spec.ProvisioningConfig, hooksDir+point.name) == nil {
					t.Errorf("%s hook is not in provisioningConfig", point.name)
				}
			}

			dropIn := fileIn(spec.ProvisioningConfig, kubeletDropInPath)
			if dropIn == nil || !strings.Contains(dropIn.Content.Inline.Data, "ExecStartPre=/opt/bin/ospe-run --point preKubelet") {
				t.Error("preKubelet drop-in is missing next to kubelet.service")
			}

			if fileIn(spec.BootstrapConfig, runnerPath) == nil || countFile(spec, runnerPath) != 1 {
				t.Error("runner must be written once, into bootstrapConfig when preBootstrap is used")
			}

			generated := &osmv1alpha1.OperatingSystemProfile{Spec: *spec}
			if err := validation.ValidateOperatingSystemProfile(generated); err != nil {
				t.Errorf("generated OSP fails webhook validation: %v", err)
			}
		})
	}
}

func TestRenderRunnerPlacement(t *testing.T) {
	base := loadDefaultOSP(t, "osp-ubuntu")

	spec := mustRender(t, base, newOSPExtension(osmv1alpha1.OperatingSystemProfileExtensionSpec{
		BaseRef: corev1.LocalObjectReference{Name: "osp-ubuntu"},
		Hooks:   &osmv1alpha1.Hooks{PreKubelet: hook("true")},
	}))
	if fileIn(spec.ProvisioningConfig, runnerPath) == nil || countFile(spec, runnerPath) != 1 {
		t.Error("without preBootstrap the runner must be in provisioningConfig only")
	}

	spec = mustRender(t, base, newOSPExtension(osmv1alpha1.OperatingSystemProfileExtensionSpec{
		BaseRef: corev1.LocalObjectReference{Name: "osp-ubuntu"},
		Files:   []osmv1alpha1.ExtensionFile{inlineFile("/etc/motd", "", "hello\n")},
	}))
	if countFile(spec, runnerPath) != 0 {
		t.Error("runner must not be written without hooks")
	}
}

func TestRenderHookScript(t *testing.T) {
	spec := mustRender(t, loadDefaultOSP(t, "osp-ubuntu"), newOSPExtension(baselineSpec()))

	tests := []struct {
		point string
		want  string
	}{
		{hookPointAfterPackages, "#!/bin/bash\n# ospe-timeout=300\n# ospe-run-once=true\n# ospe-backoff-cap=300\n# ospe-watch=/opt/bin/setup\nset -xeuo pipefail\necho afterPackages\n"},
		{hookPointAfterContainerRuntime, "#!/bin/bash\n# ospe-timeout=120\n# ospe-run-once=true\n# ospe-backoff-cap=300\n# ospe-watch=/opt/bin/setup\nset -xeuo pipefail\ncrictl pull registry.example/pause:3.10\n"},
		{hookPointPreKubelet, "#!/bin/bash\n# ospe-timeout=10\n# ospe-run-once=false\n# ospe-backoff-cap=0\n# ospe-watch=\nset -xeuo pipefail\ntest -s /usr/local/share/ca-certificates/corp-root.crt\n"},
	}
	for _, tc := range tests {
		t.Run(tc.point, func(t *testing.T) {
			hookFile := fileIn(spec.ProvisioningConfig, hooksDir+tc.point)
			if hookFile == nil {
				t.Fatal("hook file missing")
			}
			if hookFile.Content.Inline.Data != tc.want {
				t.Errorf("got %q, want %q", hookFile.Content.Inline.Data, tc.want)
			}
			if hookFile.Permissions != executablePermissions {
				t.Errorf("got permissions %d, want %d", hookFile.Permissions, executablePermissions)
			}
		})
	}
}

func TestRenderErrors(t *testing.T) {
	withoutCallSite := func(point string) func(*osmv1alpha1.OperatingSystemProfile) {
		return func(osp *osmv1alpha1.OperatingSystemProfile) {
			for i := range osp.Spec.ProvisioningConfig.Files {
				file := &osp.Spec.ProvisioningConfig.Files[i]
				file.Content.Inline.Data = strings.ReplaceAll(file.Content.Inline.Data, "--point "+point+";", ";")
			}
		}
	}

	tests := []struct {
		name       string
		osp        string
		modifyBase func(*osmv1alpha1.OperatingSystemProfile)
		spec       osmv1alpha1.OperatingSystemProfileExtensionSpec
		wantReason string
	}{
		{
			name:       "file collides with base",
			osp:        "osp-ubuntu",
			spec:       osmv1alpha1.OperatingSystemProfileExtensionSpec{Files: []osmv1alpha1.ExtensionFile{inlineFile(setupScript, "", "")}},
			wantReason: osmv1alpha1.ExtensionReasonCollisionWithBase,
		},
		{
			name:       "file collides with a container runtime file",
			osp:        "osp-ubuntu",
			spec:       osmv1alpha1.OperatingSystemProfileExtensionSpec{Files: []osmv1alpha1.ExtensionFile{inlineFile("/etc/crictl.yaml", "", "")}},
			wantReason: osmv1alpha1.ExtensionReasonCollisionWithBase,
		},
		{
			name:       "unit collides with base",
			osp:        "osp-flatcar",
			spec:       osmv1alpha1.OperatingSystemProfileExtensionSpec{Units: []osmv1alpha1.ExtensionUnit{{Unit: osmv1alpha1.Unit{Name: "setup.service"}}}},
			wantReason: osmv1alpha1.ExtensionReasonCollisionWithBase,
		},
		{
			name:       "base without call site",
			osp:        "osp-rhel",
			modifyBase: withoutCallSite(hookPointAfterPackages),
			spec:       osmv1alpha1.OperatingSystemProfileExtensionSpec{Hooks: &osmv1alpha1.Hooks{AfterPackages: hook("true")}},
			wantReason: osmv1alpha1.ExtensionReasonHookPointNotFound,
		},
		{
			name: "base without kubelet unit",
			osp:  "osp-amzn2",
			modifyBase: func(osp *osmv1alpha1.OperatingSystemProfile) {
				for i := range osp.Spec.ProvisioningConfig.Files {
					if osp.Spec.ProvisioningConfig.Files[i].Path == kubeletUnitPath {
						osp.Spec.ProvisioningConfig.Files[i].Path = "/etc/systemd/system/other.service"
					}
				}
			},
			spec:       osmv1alpha1.OperatingSystemProfileExtensionSpec{Hooks: &osmv1alpha1.Hooks{PreKubelet: hook("true")}},
			wantReason: osmv1alpha1.ExtensionReasonHookUnitNotFound,
		},
		{
			name: "unit named like a base unit file",
			osp:  "osp-flatcar",
			spec: osmv1alpha1.OperatingSystemProfileExtensionSpec{Units: []osmv1alpha1.ExtensionUnit{
				{Unit: osmv1alpha1.Unit{Name: kubeletUnitName, Content: ptr.To("[Service]\nExecStart=/bin/true\n")}},
			}},
			wantReason: osmv1alpha1.ExtensionReasonCollisionWithBase,
		},
		{
			name:       "file at the path of a base unit",
			osp:        "osp-flatcar",
			spec:       osmv1alpha1.OperatingSystemProfileExtensionSpec{Files: []osmv1alpha1.ExtensionFile{inlineFile(systemdUnitDir+"setup.service", "", "[Unit]\n")}},
			wantReason: osmv1alpha1.ExtensionReasonCollisionWithBase,
		},
		{
			name: "file without inline content",
			osp:  "osp-ubuntu",
			spec: osmv1alpha1.OperatingSystemProfileExtensionSpec{Files: []osmv1alpha1.ExtensionFile{
				{File: osmv1alpha1.File{Path: "/etc/corp/empty"}},
			}},
			wantReason: osmv1alpha1.ExtensionReasonInvalidProfile,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base := loadDefaultOSP(t, tc.osp)
			if tc.modifyBase != nil {
				tc.modifyBase(base)
			}
			_, err := Render(base, newOSPExtension(tc.spec))
			if got := renderReason(t, err); got != tc.wantReason {
				t.Errorf("got reason %s, want %s (%v)", got, tc.wantReason, err)
			}
		})
	}
}

func TestRenderKubeletAsUnit(t *testing.T) {
	base := loadDefaultOSP(t, "osp-flatcar")
	cfg := &base.Spec.ProvisioningConfig
	for i, file := range cfg.Files {
		if file.Path == kubeletUnitPath {
			cfg.Files = append(cfg.Files[:i], cfg.Files[i+1:]...)
			cfg.Units = append(cfg.Units, osmv1alpha1.Unit{Name: kubeletUnitName, Content: ptr.To(file.Content.Inline.Data)})
			break
		}
	}

	spec := mustRender(t, base, newOSPExtension(osmv1alpha1.OperatingSystemProfileExtensionSpec{Hooks: &osmv1alpha1.Hooks{PreKubelet: hook("true")}}))

	for _, unit := range spec.ProvisioningConfig.Units {
		if unit.Name == kubeletUnitName {
			if len(unit.DropIns) != 1 || unit.DropIns[0].Name != kubeletDropInName {
				t.Fatalf("expected the %s drop-in, got %+v", kubeletDropInName, unit.DropIns)
			}
			return
		}
	}
	t.Fatal("kubelet unit missing")
}

func TestRenderVersion(t *testing.T) {
	base := loadDefaultOSP(t, "osp-ubuntu")
	ospExtension := newOSPExtension(baselineSpec())

	first := mustRender(t, base, ospExtension).Version
	if again := mustRender(t, base, ospExtension).Version; again != first {
		t.Errorf("version is not deterministic: %s != %s", first, again)
	}
	if !strings.HasPrefix(first, base.Spec.Version+"+ext.") || len(first) != len(base.Spec.Version)+len("+ext.")+8 {
		t.Errorf("unexpected version format %s", first)
	}

	changedOSPExtension := ospExtension.DeepCopy()
	changedOSPExtension.Spec.Hooks.AfterPackages = hook("echo changed")
	if changed := mustRender(t, base, changedOSPExtension).Version; changed == first {
		t.Error("version must change when the extension changes")
	}

	newBase := base.DeepCopy()
	newBase.Spec.Version = "v9.9.9"
	if version := mustRender(t, newBase, ospExtension).Version; !strings.HasPrefix(version, "v9.9.9+ext.") {
		t.Errorf("version must follow the base version, got %s", version)
	}

	newBase.Spec.Version = "v1.2.3+build.5"
	if version := mustRender(t, newBase, ospExtension).Version; !strings.HasPrefix(version, "v1.2.3+build.5.ext.") {
		t.Errorf("existing build metadata must be extended, got %s", version)
	}
}

func TestEscapeTemplateRoundTrip(t *testing.T) {
	inputs := []string{
		`crictl inspecti -o go-template --template '{{.status.id}}' pause`,
		`{{{ a }}} {{- x -}} }} {{`,
		"{{`raw`}} {{/* c */}} {{end}}",
		"no braces at all",
		"",
	}
	for _, input := range inputs {
		tmpl, err := template.New("f").Parse(escapeTemplate(input))
		if err != nil {
			t.Fatalf("parse %q: %v", input, err)
		}
		var out bytes.Buffer
		if err := tmpl.Execute(&out, struct{ KubeVersion string }{}); err != nil {
			t.Fatalf("execute %q: %v", input, err)
		}
		if out.String() != input {
			t.Errorf("got %q, want %q", out.String(), input)
		}
	}
}

func TestHasCallSite(t *testing.T) {
	script := "if [ -x /opt/bin/ospe-run ]; then /opt/bin/ospe-run --point preKubeletX; fi\n/opt/bin/ospe-run --point afterPackages"
	if hasCallSite(script, hookPointPreKubelet) {
		t.Error("prefix of another name must not match")
	}
	if !hasCallSite(script, hookPointAfterPackages) {
		t.Error("call site at end of script must match")
	}
}

func TestRenderGolden(t *testing.T) {
	base := loadDefaultOSP(t, "osp-ubuntu")
	ospExtension := newOSPExtension(baselineSpec())
	ospExtension.Spec.Hooks.AfterContainerRuntime.Commands = []string{`crictl inspecti -o go-template --template '{{.status.id}}' pause`}

	spec := mustRender(t, base, ospExtension)
	// Only the files the extension adds, so base OSP updates do not churn the fixture.
	added := osmv1alpha1.OperatingSystemProfileSpec{
		BootstrapConfig:    osmv1alpha1.OSPConfig{Files: spec.BootstrapConfig.Files[len(base.Spec.BootstrapConfig.Files):]},
		ProvisioningConfig: osmv1alpha1.OSPConfig{Files: spec.ProvisioningConfig.Files[len(base.Spec.ProvisioningConfig.Files):]},
	}

	out, err := yaml.Marshal(added)
	if err != nil {
		t.Fatal(err)
	}
	testUtil.CompareOutput(t, "ospe-ubuntu-additions.yaml", string(out), *update)
}
