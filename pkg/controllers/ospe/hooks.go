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
	"fmt"
	"strconv"
	"strings"

	osmv1alpha1 "k8c.io/operating-system-manager/pkg/crd/osm/v1alpha1"
)

const (
	hookPointPreBootstrap          = "preBootstrap"
	hookPointPreProvisioning       = "preProvisioning"
	hookPointAfterPackages         = "afterPackages"
	hookPointAfterContainerRuntime = "afterContainerRuntime"
	hookPointBeforeKubeletStart    = "beforeKubeletStart"
	hookPointPostProvisioning      = "postProvisioning"
	hookPointPreKubelet            = "preKubelet"

	defaultTimeoutSeconds    = 300
	defaultBackoffCapSeconds = 300
	preKubeletTimeoutSeconds = 10
	// systemd already spaces kubelet restarts (RestartSec=10); a runner sleep would eat into the
	// kubelet's 90 s start timeout.
	preKubeletBackoffCapSeconds = 0

	// The runner reads these header lines, so it needs no knowledge of individual hook points.
	hookHeaderPrefix     = "# ospe-"
	hookHeaderTimeout    = "timeout"
	hookHeaderRunOnce    = "run-once"
	hookHeaderBackoffCap = "backoff-cap"
	hookHeaderWatch      = "watch"
)

// supportedBaseOSPs are the default OSPs that carry the hook call sites; only these can be extended.
// The CEL rule on spec.baseRef lists the same names.
var supportedBaseOSPs = []string{"osp-amzn2", "osp-flatcar", "osp-rhel", "osp-rockylinux", "osp-ubuntu"}

// hookPoint describes one hook point: which API field holds it, how it is wired into the base,
// and how the runner executes it.
type hookPoint struct {
	name                  string
	hook                  func(*osmv1alpha1.Hooks) *osmv1alpha1.Hook
	target                hookTarget
	runOnce               bool
	defaultTimeoutSeconds int32
	backoffCapSeconds     int32
}

// hookPoints are in boot order. A new hook point is an API field plus one entry here.
var hookPoints = []hookPoint{
	onceIn(hookPointPreBootstrap, bootstrapScript, func(hooks *osmv1alpha1.Hooks) *osmv1alpha1.Hook { return hooks.PreBootstrap }),
	onceIn(hookPointPreProvisioning, setupScript, func(hooks *osmv1alpha1.Hooks) *osmv1alpha1.Hook { return hooks.PreProvisioning }),
	onceIn(hookPointAfterPackages, setupScript, func(hooks *osmv1alpha1.Hooks) *osmv1alpha1.Hook { return hooks.AfterPackages }),
	onceIn(hookPointAfterContainerRuntime, setupScript, func(hooks *osmv1alpha1.Hooks) *osmv1alpha1.Hook { return hooks.AfterContainerRuntime }),
	onceIn(hookPointBeforeKubeletStart, setupScript, func(hooks *osmv1alpha1.Hooks) *osmv1alpha1.Hook { return hooks.BeforeKubeletStart }),
	onceIn(hookPointPostProvisioning, setupScript, func(hooks *osmv1alpha1.Hooks) *osmv1alpha1.Hook { return hooks.PostProvisioning }),
	{
		name:                  hookPointPreKubelet,
		hook:                  func(hooks *osmv1alpha1.Hooks) *osmv1alpha1.Hook { return hooks.PreKubelet },
		target:                unitDropIn{unitName: kubeletUnitName, dropInName: kubeletDropInName},
		defaultTimeoutSeconds: preKubeletTimeoutSeconds,
		backoffCapSeconds:     preKubeletBackoffCapSeconds,
	},
}

// onceIn is a hook point that runs once, called from a provisioning script.
func onceIn(name, script string, hook func(*osmv1alpha1.Hooks) *osmv1alpha1.Hook) hookPoint {
	return hookPoint{
		name:                  name,
		hook:                  hook,
		target:                scriptCallSite{path: script},
		runOnce:               true,
		defaultTimeoutSeconds: defaultTimeoutSeconds,
		backoffCapSeconds:     defaultBackoffCapSeconds,
	}
}

// script renders the hook file: the header the runner reads, then the escaped commands.
func (p hookPoint) script(hook *osmv1alpha1.Hook) string {
	timeout := p.defaultTimeoutSeconds
	if hook.TimeoutSeconds != nil {
		timeout = *hook.TimeoutSeconds
	}

	var script strings.Builder
	script.WriteString("#!/bin/bash\n")
	for _, header := range [][2]string{
		{hookHeaderTimeout, strconv.Itoa(int(timeout))},
		{hookHeaderRunOnce, strconv.FormatBool(p.runOnce)},
		{hookHeaderBackoffCap, strconv.Itoa(int(p.backoffCapSeconds))},
		{hookHeaderWatch, p.target.watchedScript()},
	} {
		fmt.Fprintf(&script, "%s%s=%s\n", hookHeaderPrefix, header[0], header[1])
	}
	script.WriteString("set -xeuo pipefail\n")
	for _, command := range hook.Commands {
		script.WriteString(escapeTemplate(command))
		script.WriteString("\n")
	}
	return script.String()
}

type addFileFunc func(*osmv1alpha1.OSPConfig, osmv1alpha1.File) error

// hookTarget is where a base OSP calls the runner for a hook point.
type hookTarget interface {
	// attach wires the hook point into spec and returns the phase the hook file belongs to.
	attach(spec *osmv1alpha1.OperatingSystemProfileSpec, baseName, point string, addFile addFileFunc) (*osmv1alpha1.OSPConfig, error)
	// watchedScript is the script the runner watches for edits by the hook; empty for none.
	watchedScript() string
}

// scriptCallSite is a hook point called by a `ospe-run --point <name>` line the base already has in a script.
type scriptCallSite struct {
	path string
}

func (s scriptCallSite) attach(spec *osmv1alpha1.OperatingSystemProfileSpec, baseName, point string, _ addFileFunc) (*osmv1alpha1.OSPConfig, error) {
	cfg, script := findFile(spec, s.path)
	if cfg == nil || !hasCallSite(script, point) {
		return nil, renderErrorf(osmv1alpha1.ExtensionReasonHookPointNotFound, "base %s has no call site for hook %s in %s", baseName, point, s.path)
	}
	return cfg, nil
}

func (s scriptCallSite) watchedScript() string {
	return s.path
}

// unitDropIn is a hook point called from an ExecStartPre drop-in that OSM adds to a systemd unit of the base.
type unitDropIn struct {
	unitName   string
	dropInName string
}

func (u unitDropIn) attach(spec *osmv1alpha1.OperatingSystemProfileSpec, baseName, point string, addFile addFileFunc) (*osmv1alpha1.OSPConfig, error) {
	content := "[Service]\nExecStartPre=" + runnerPath + runnerPointFlag + point + "\n"

	// The unit is either a file or a unit entry, depending on the base.
	unitPath := systemdUnitDir + u.unitName
	if cfg, _ := findFile(spec, unitPath); cfg != nil {
		file := osmv1alpha1.File{
			Path:        unitPath + ".d/" + u.dropInName,
			Permissions: filePermissions,
			Content:     osmv1alpha1.FileContent{Inline: &osmv1alpha1.FileContentInline{Data: content}},
		}
		return cfg, addFile(cfg, file)
	}

	for _, cfg := range []*osmv1alpha1.OSPConfig{&spec.BootstrapConfig, &spec.ProvisioningConfig} {
		for i := range cfg.Units {
			if cfg.Units[i].Name == u.unitName {
				cfg.Units[i].DropIns = append(cfg.Units[i].DropIns, osmv1alpha1.DropIn{Name: u.dropInName, Content: content})
				return cfg, nil
			}
		}
	}

	return nil, renderErrorf(osmv1alpha1.ExtensionReasonHookUnitNotFound, "base %s has no %s for hook %s", baseName, u.unitName, point)
}

func (u unitDropIn) watchedScript() string {
	return ""
}
