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
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	osmv1alpha1 "k8c.io/operating-system-manager/pkg/crd/osm/v1alpha1"
)

const (
	runnerName        = "ospe-run"
	runnerPath        = "/opt/bin/" + runnerName
	runnerPointFlag   = " --point "
	hooksDir          = "/opt/ospe/hooks/"
	bootstrapScript   = "/opt/bin/bootstrap"
	setupScript       = "/opt/bin/setup"
	systemdUnitDir    = "/etc/systemd/system/"
	kubeletUnitName   = "kubelet.service"
	kubeletUnitPath   = systemdUnitDir + kubeletUnitName
	kubeletDropInName = "99-ospe-hooks.conf"
	kubeletDropInPath = kubeletUnitPath + ".d/" + kubeletDropInName

	// Semver allows one build-metadata section; an existing one is extended instead.
	versionSuffix         = "+ext."
	versionSuffixExtended = ".ext."
	versionHashLength     = 8

	templateActionOpen        = "{{"
	escapedTemplateActionOpen = `{{"{{"}}`

	executablePermissions = 755
	filePermissions       = 644
)

//go:embed ospe-run
var runnerScript string

// RenderError is a problem with the extension or its base that a user has to fix.
// Reason is the Ready condition reason.
type RenderError struct {
	Reason  string
	Message string
}

func (e *RenderError) Error() string {
	return e.Message
}

func renderErrorf(reason, format string, args ...any) *RenderError {
	return &RenderError{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// GeneratedName returns the name of the OSP generated for an extension.
func GeneratedName(ospExtensionName string) string {
	return osmv1alpha1.GeneratedOSPNamePrefix + ospExtensionName
}

// Render returns the spec of the generated OSP: the base spec plus the extension's files, units and hooks.
// Problems the user has to fix are returned as *RenderError.
func Render(base *osmv1alpha1.OperatingSystemProfile, ospExtension *osmv1alpha1.OperatingSystemProfileExtension) (*osmv1alpha1.OperatingSystemProfileSpec, error) {
	spec := base.Spec.DeepCopy()
	takenPaths := basePaths(spec)

	addFile := func(cfg *osmv1alpha1.OSPConfig, file osmv1alpha1.File) error {
		if takenPaths[file.Path] {
			return renderErrorf(osmv1alpha1.ExtensionReasonCollisionWithBase, "file %s already exists in base %s", file.Path, base.Name)
		}
		takenPaths[file.Path] = true
		cfg.Files = append(cfg.Files, file)
		return nil
	}

	for _, ospExtensionFile := range ospExtension.Spec.Files {
		file := *ospExtensionFile.File.DeepCopy()
		// OSC rendering dereferences inline content; the CRD requires it, this covers older CRDs.
		if file.Content.Inline == nil {
			return nil, renderErrorf(osmv1alpha1.ExtensionReasonInvalidProfile, "file %s has no content.inline", file.Path)
		}
		file.Content.Inline.Data = escapeTemplate(file.Content.Inline.Data)
		if err := addFile(phaseConfig(spec, ospExtensionFile.Phase), file); err != nil {
			return nil, err
		}
	}

	for _, ospExtensionUnit := range ospExtension.Spec.Units {
		unitPath := systemdUnitDir + ospExtensionUnit.Name
		if takenPaths[unitPath] {
			return nil, renderErrorf(osmv1alpha1.ExtensionReasonCollisionWithBase, "unit %s already exists in base %s", ospExtensionUnit.Name, base.Name)
		}
		takenPaths[unitPath] = true
		cfg := phaseConfig(spec, ospExtensionUnit.Phase)
		cfg.Units = append(cfg.Units, *ospExtensionUnit.Unit.DeepCopy())
	}

	if ospExtension.Spec.Hooks != nil {
		if err := addHooks(spec, base.Name, ospExtension.Spec.Hooks, addFile); err != nil {
			return nil, err
		}
	}

	version, err := generatedVersion(spec, base.Spec.Version)
	if err != nil {
		return nil, err
	}
	spec.Version = version

	return spec, nil
}

func addHooks(spec *osmv1alpha1.OperatingSystemProfileSpec, baseName string, hooks *osmv1alpha1.Hooks, addFile addFileFunc) error {
	var runnerCfg *osmv1alpha1.OSPConfig

	for _, point := range hookPoints {
		hook := point.hook(hooks)
		if hook == nil {
			continue
		}

		cfg, err := point.target.attach(spec, baseName, point.name, addFile)
		if err != nil {
			return err
		}

		if err := addFile(cfg, executable(hooksDir+point.name, point.script(hook))); err != nil {
			return err
		}

		// The runner goes into the earliest phase that runs a hook; the file stays on disk for later phases.
		if runnerCfg == nil || cfg == &spec.BootstrapConfig {
			runnerCfg = cfg
		}
	}

	if runnerCfg == nil {
		return nil
	}

	return addFile(runnerCfg, executable(runnerPath, runnerScript))
}

func executable(path, content string) osmv1alpha1.File {
	return osmv1alpha1.File{
		Path:        path,
		Permissions: executablePermissions,
		Content:     osmv1alpha1.FileContent{Inline: &osmv1alpha1.FileContentInline{Data: content}},
	}
}

// escapeTemplate makes content render as itself when OSM renders OSP files as Go templates: only "{{" opens an action.
func escapeTemplate(content string) string {
	return strings.ReplaceAll(content, templateActionOpen, escapedTemplateActionOpen)
}

// hasCallSite reports whether script calls the runner for the given point, as a whole word.
func hasCallSite(script, point string) bool {
	needle := runnerName + runnerPointFlag + point
	for rest := script; ; {
		index := strings.Index(rest, needle)
		if index < 0 {
			return false
		}
		rest = rest[index+len(needle):]
		if rest == "" || !isNameChar(rest[0]) {
			return true
		}
	}
}

func isNameChar(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-'
}

func phaseConfig(spec *osmv1alpha1.OperatingSystemProfileSpec, phase string) *osmv1alpha1.OSPConfig {
	if phase == osmv1alpha1.PhaseBootstrap {
		return &spec.BootstrapConfig
	}
	return &spec.ProvisioningConfig
}

// findFile returns the phase that holds path and the file's inline content.
func findFile(spec *osmv1alpha1.OperatingSystemProfileSpec, path string) (*osmv1alpha1.OSPConfig, string) {
	for _, cfg := range []*osmv1alpha1.OSPConfig{&spec.BootstrapConfig, &spec.ProvisioningConfig} {
		for _, file := range cfg.Files {
			if file.Path == path {
				if file.Content.Inline == nil {
					return cfg, ""
				}
				return cfg, file.Content.Inline.Data
			}
		}
	}
	return nil, ""
}

// basePaths returns every path the base writes. A unit counts as its file under /etc/systemd/system/,
// so a unit and a unit file of the same name collide.
func basePaths(spec *osmv1alpha1.OperatingSystemProfileSpec) map[string]bool {
	paths := map[string]bool{}
	for _, cfg := range []*osmv1alpha1.OSPConfig{&spec.BootstrapConfig, &spec.ProvisioningConfig} {
		for _, file := range cfg.Files {
			paths[file.Path] = true
		}
		for _, unit := range cfg.Units {
			paths[systemdUnitDir+unit.Name] = true
		}
		for _, runtime := range cfg.SupportedContainerRuntimes {
			for _, file := range runtime.Files {
				paths[file.Path] = true
			}
		}
	}
	return paths
}

// generatedVersion is the base version plus a hash of the rendered spec, so every content change
// gets a new version, which the OSP immutability webhook requires and OSC rotation compares.
func generatedVersion(spec *osmv1alpha1.OperatingSystemProfileSpec, baseVersion string) (string, error) {
	unversioned := *spec
	unversioned.Version = ""
	specJSON, err := json.Marshal(unversioned)
	if err != nil {
		return "", fmt.Errorf("failed to hash generated spec: %w", err)
	}
	specHash := sha256.Sum256(specJSON)

	separator := versionSuffix
	if strings.Contains(baseVersion, "+") {
		separator = versionSuffixExtended
	}
	return baseVersion + separator + hex.EncodeToString(specHash[:])[:versionHashLength], nil
}
